// Package rpc implements Reflect's Pi-style RPC mode: a long-lived
// subprocess controlled through JSON records on stdin/stdout.
//
// Protocol (one JSON object per line, LF-framed):
//
//	stdin  command:    {"id":"1","type":"prompt","message":"..."}
//	stdout response:   {"id":"1","type":"response","command":"prompt","success":true,"data":{...}}
//	stdout event:      {"type":"message_update","delta":"..."} etc.
//
// Unlike ACP, RPC is language-independent and session-less by default:
// each `prompt` runs against a fresh session built by the factory, and
// events stream as the agent works. The server never writes anything
// except protocol records to stdout; diagnostics go to stderr.
package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/prompttemplates"
)

// SessionFactory builds a fresh configured session for each prompt.
type SessionFactory func(cwd string) (*engine.Session, error)

// record is a protocol frame.
type record struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Type   string          `json:"type"`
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
	factory SessionFactory
	mu      sync.Mutex
	w       io.Writer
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
// Dispatch is inline: prompts run against a persistent session, so
// concurrent prompts would interleave AddUser/Stream calls on shared
// session state.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.closeSession() // fires session_end lifecycle event
	s.mu.Lock()
	s.w = w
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
	for scanner.Scan() {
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
		// Dispatch inline: RPC has no server-initiated requests, so there is
		// no reader deadlock to avoid, and inline dispatch keeps responses
		// in request order.
		s.dispatch(ctx, cmd.ID, cmd.Type, cmd.Params, cmd.Message, cmd.CWD)
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

func boolPtr(b bool) *bool { return &b }

func (s *Server) write(r record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.w == nil {
		return
	}
	data, _ := json.Marshal(r)
	_, _ = fmt.Fprintf(s.w, "%s\n", data)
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
		s.write(record{ID: id, Type: "response", Command: "prompt", Success: boolPtr(true), Data: map[string]any{"disposition": "started", "cwd": cwd}})
		s.runPrompt(ctx, msg, cwd)
	case "get_state":
		s.write(record{ID: id, Type: "response", Command: "get_state", Success: boolPtr(true), Data: map[string]any{"server": "reflect", "version": "1.3.1"}})
	case "ping":
		s.write(record{ID: id, Type: "response", Command: "ping", Success: boolPtr(true), Data: map[string]any{"pong": true}})
	default:
		s.write(record{ID: id, Type: "response", Command: typ, Success: boolPtr(false), Error: &rpcError{Message: "unknown command: " + typ}})
	}
}

// sessionFor returns the persistent session for cwd, rebuilding it (and
// closing the previous one) when the working directory changes.
func (s *Server) sessionFor(cwd string) (*engine.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	s.mu.Lock()
	sess := s.session
	s.session = nil
	s.sessCWD = ""
	s.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
}

func (s *Server) runPrompt(ctx context.Context, message, cwd string) {
	if expanded, ok := prompttemplates.ExpandInvocation(cwd, message, nil); ok {
		message = expanded
	}
	sess, err := s.sessionFor(cwd)
	if err != nil {
		s.write(record{Type: "agent_error", Error: &rpcError{Message: err.Error()}})
		return
	}
	sess.AddUser(message)
	events, err := sess.Stream(ctx)
	if err != nil {
		s.write(record{Type: "agent_error", Error: &rpcError{Message: err.Error()}})
		return
	}
	settled := map[string]any{"session_id": sess.SessionID()}
	for ev := range events {
		switch ev.Type {
		case "done":
			if ev.StopReason != "" {
				settled["stop_reason"] = ev.StopReason
			}
		case "content":
			if ev.Content != "" {
				s.write(record{Type: "message_update", Data: map[string]any{"delta": ev.Content}})
			}
		case "thinking":
			if ev.Content != "" {
				s.write(record{Type: "thinking_update", Data: map[string]any{"delta": ev.Content}})
			}
		case "tool_use":
			s.write(record{Type: "tool_call", Data: map[string]any{"id": ev.ToolID, "name": ev.ToolName}})
		case "tool_result":
			s.write(record{Type: "tool_result", Data: map[string]any{"id": ev.ToolID, "name": ev.ToolName, "content": ev.Content, "is_error": ev.ToolState == engine.ToolStateFailed || ev.ToolState == engine.ToolStateCancelled || ev.ToolState == engine.ToolStateTimedOut}})
		case "usage":
			if ev.Usage != nil {
				s.write(record{Type: "usage", Data: map[string]any{
					"prompt_tokens":      ev.Usage.PromptTokens,
					"completion_tokens":  ev.Usage.CompletionTokens,
					"cache_read_tokens":  ev.Usage.CacheReadTokens,
					"cache_write_tokens": ev.Usage.CacheWriteTokens,
				}})
			}
		case "error":
			s.write(record{Type: "agent_error", Error: &rpcError{Message: ev.Content}})
		}
	}
	s.write(record{Type: "agent_settled", Data: settled})
}

// ServeStdioWithSignals wires SIGINT/SIGTERM to orderly shutdown.
func ServeStdioWithSignals(factory SessionFactory) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return New(factory).ServeStdio(ctx)
}
