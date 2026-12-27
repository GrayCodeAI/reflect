// Package rpc implements Reflect's Pi-style RPC mode: a long-lived
// subprocess controlled through JSON records on stdin/stdout.
//
// Protocol (one JSON object per line, LF-framed):
//
//	stdin  command:    {"id":"1","type":"prompt","message":"..."}
//	stdout response:   {"id":"1","type":"response","command":"prompt","success":true,"data":{...}}
//	stdout event:      {"type":"message_update","run_id":"...","data":{"delta":"..."}}
//
// One worker owns the persistent session. The reader continues handling
// control messages while the worker streams events.
package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/prompttemplates"
)

// SessionFactory creates the session at startup or when the project changes.
type SessionFactory func(cwd string) (*engine.Session, error)

// record is a protocol frame.
type record struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Type   string          `json:"type"`
	RunID  string          `json:"run_id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	// response fields
	Command string    `json:"command,omitempty"`
	Success *bool     `json:"success,omitempty"`
	Data    any       `json:"data,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Message string `json:"message"`
	Code    string `json:"code,omitempty"`
}

type promptParams struct {
	Message string `json:"message"`
	CWD     string `json:"cwd,omitempty"`
}

// Server serves RPC over stdin/stdout.
type Server struct {
	factory     SessionFactory
	mu          sync.Mutex
	w           io.Writer
	writeErr    error
	abort       context.CancelFunc
	worker      sync.WaitGroup
	active      *promptRun
	queued      []*promptRun
	queuedBytes int
	// session is the persistent per-server session. Prompts append to it
	// instead of rebuilding, so conversation state survives across
	// prompts. It is lazily created on the first prompt and rebuilt when
	// a prompt arrives for a different cwd.
	session *engine.Session
	sessCWD string
}

// New creates an RPC server backed by factory.
func New(factory SessionFactory) *Server { return &Server{factory: factory} }

// ServeStdio runs the server until stdin EOF or ctx cancellation.
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.Serve(ctx, os.Stdin, os.Stdout)
}

// Serve reads JSONL commands from r and writes protocol records to w.
// EOF drains accepted prompts. Cancellation stops the active turn and
// discards its queue. Only one worker may access the session at a time.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.closeSession() // fires session_end lifecycle event
	s.mu.Lock()
	s.w, s.abort, s.writeErr = w, cancel, nil
	s.mu.Unlock()
	stop := context.AfterFunc(ctx, func() {
		if c, ok := r.(io.Closer); ok {
			_ = c.Close()
		}
		if c, ok := w.(io.Closer); ok {
			_ = c.Close()
		}
	})
	defer stop()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for ctx.Err() == nil && scanner.Scan() {
		if ctx.Err() != nil {
			break
		}
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var cmd struct {
			ID     json.RawMessage `json:"id"`
			Type   string          `json:"type"`
			Params json.RawMessage `json:"params"`
			// prompt may arrive as a top-level field (Pi style) or in params.
			Message string `json:"message,omitempty"`
			CWD     string `json:"cwd,omitempty"`
		}
		if err := json.Unmarshal(line, &cmd); err != nil {
			s.write(record{Type: "response", Command: "parse", Success: boolPtr(false), Error: &rpcError{Message: "parse error: " + err.Error()}})
			continue
		}
		if cmd.Type == "" {
			continue
		}
		s.dispatch(ctx, cmd.ID, cmd.Type, cmd.Params, cmd.Message, cmd.CWD)
	}
	var readErr error
	if ctx.Err() == nil {
		readErr = scanner.Err()
		if readErr != nil {
			cancel()
		}
	}
	s.worker.Wait()
	if s.writeErr != nil {
		return s.writeErr
	}
	return readErr
}

func boolPtr(b bool) *bool { return &b }

func (s *Server) write(r record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeLocked(r)
}

func (s *Server) writeLocked(r record) {
	if s.w == nil || s.writeErr != nil {
		return
	}
	if err := json.NewEncoder(s.w).Encode(r); err != nil {
		// A disconnected client can no longer see or stop pending work.
		s.writeErr = fmt.Errorf("write RPC response: %w", err)
		s.abort()
	}
}

func (s *Server) dispatch(ctx context.Context, id json.RawMessage, typ string, params json.RawMessage, message, cwd string) {
	switch typ {
	case "prompt":
		msg := message
		if msg == "" && len(params) > 0 {
			var p promptParams
			_ = json.Unmarshal(params, &p)
			msg = p.Message
			if cwd == "" {
				cwd = p.CWD
			}
		}
		if strings.TrimSpace(msg) == "" {
			s.write(record{ID: id, Type: "response", Command: "prompt", Success: boolPtr(false), Error: &rpcError{Message: "message is required"}})
			return
		}
		if cwd == "" {
			if wd, err := os.Getwd(); err == nil {
				cwd = wd
			}
		}
		s.submit(ctx, id, msg, cwd)
	case "get_state":
		s.state(id)
	case "cancel":
		s.cancelRun(id, params)
	case "ping":
		s.write(record{ID: id, Type: "response", Command: "ping", Success: boolPtr(true), Data: map[string]any{"pong": true}})
	default:
		s.write(record{ID: id, Type: "response", Command: typ, Success: boolPtr(false), Error: &rpcError{Message: "unknown command: " + typ}})
	}
}

// sessionFor returns the persistent session for cwd, rebuilding it (and
// closing the previous one) when the working directory changes.
func (s *Server) sessionFor(cwd string) (*engine.Session, error) {
	if s.session != nil && s.sessCWD == cwd {
		return s.session, nil
	}
	if s.session != nil {
		s.session.Close()
	}
	sess, err := s.factory(cwd)
	if err != nil {
		s.session = nil
		s.sessCWD = ""
		return nil, err
	}
	s.session = sess
	s.sessCWD = cwd
	return sess, nil
}

// closeSession closes the persistent session (idempotent) so its
// session_end lifecycle event fires once, at shutdown.
func (s *Server) closeSession() {
	sess := s.session
	s.session = nil
	s.sessCWD = ""
	if sess != nil {
		sess.Close()
	}
}

func (s *Server) runPrompt(run *promptRun) (result outcome) {
	ctx, message, cwd := run.ctx, run.message, run.cwd
	emit := func(r record) {
		r.RunID = run.id
		s.write(r)
	}
	fail := func(detail string) {
		result.failed = true
		if ctx.Err() == nil {
			emit(record{Type: "agent_error", Error: &rpcError{Message: detail}})
		}
	}
	if ctx.Err() != nil {
		return
	}
	if expanded, ok := prompttemplates.ExpandInvocation(cwd, message, nil); ok {
		message = expanded
	}
	sess, err := s.sessionFor(cwd)
	if err != nil {
		fail(err.Error())
		return
	}
	result.sessionID = sess.SessionID()
	if ctx.Err() != nil {
		return
	}
	sess.AddUser(message)
	events, err := sess.Stream(ctx)
	if err != nil {
		fail(err.Error())
		return
	}
	for ev := range events {
		switch ev.Type {
		case "done":
			if ev.StopReason != "" {
				result.reason = ev.StopReason
			}
		case "content":
			if ev.Content != "" {
				emit(record{Type: "message_update", Data: map[string]any{"delta": ev.Content}})
			}
		case "thinking":
			if ev.Content != "" {
				emit(record{Type: "thinking_update", Data: map[string]any{"delta": ev.Content}})
			}
		case "tool_use":
			emit(record{Type: "tool_call", Data: map[string]any{"id": ev.ToolID, "name": ev.ToolName}})
		case "tool_result":
			emit(record{Type: "tool_result", Data: map[string]any{"id": ev.ToolID, "name": ev.ToolName, "content": ev.Content, "is_error": ev.ToolState == engine.ToolStateFailed || ev.ToolState == engine.ToolStateCancelled || ev.ToolState == engine.ToolStateTimedOut}})
		case "usage":
			if ev.Usage != nil {
				emit(record{Type: "usage", Data: map[string]any{
					"prompt_tokens":      ev.Usage.PromptTokens,
					"completion_tokens":  ev.Usage.CompletionTokens,
					"cache_read_tokens":  ev.Usage.CacheReadTokens,
					"cache_write_tokens": ev.Usage.CacheWriteTokens,
				}})
			}
		case "error":
			fail(ev.Content)
		}
	}
	return result
}
