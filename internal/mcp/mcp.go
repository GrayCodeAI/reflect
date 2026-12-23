package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	reflectmod "github.com/GrayCodeAI/reflect"
	reflectenv "github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

// clientVersion is the reflect version reported in MCP `initialize` clientInfo.
// It is wired at startup by main.go from the canonical reflect version (the
// embedded VERSION file, optionally injected via ldflags).
var clientVersion = reflectmod.Version

// SetClientVersion lets main.go propagate the canonical reflect version into
// this package without creating an import cycle with cmd.
func SetClientVersion(v string) { clientVersion = v }

// ClientVersion returns the version SetClientVersion set.
func ClientVersion() string { return clientVersion }

// Server represents a connected MCP server.
type Server struct {
	Name       string
	Command    string
	Args       []string
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdout     io.ReadCloser
	mu         sync.Mutex // serializes writes to stdin
	reader     *bufio.Scanner
	nextID     int
	pending    map[int]chan json.RawMessage // response channels keyed by request ID
	pendErrors map[int]string               // error details keyed by request ID
	endCause   string                       // why the stdout reader stopped, if it failed
	pendMu     sync.Mutex                   // guards nextID and the fields after it
	closeOnce  sync.Once
	closeErr   error
	// dead is set once the stdout reader stops (oversized response, server
	// crash, …). New calls fail fast instead of hanging until the timeout,
	// and the child process is killed so it cannot linger (M7).
	dead     atomic.Bool
	deadOnce sync.Once
	// callTimeout bounds a single request when the caller's context has no
	// sooner deadline (per-server timeout from config; 0 = defaultCallTimeout).
	callTimeout time.Duration
}

// Tool is a tool exposed by an MCP server.
type Tool struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"inputSchema"`
	// Annotations are the server's advisory behavior hints (read-only,
	// destructive, open-world). They never grant trust — see
	// tool.MCPTool.ApprovalCategory — but they map to an approval category.
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// Resource is a resource exposed by an MCP server.
type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	MimeType    string `json:"mimeType,omitempty"`
	Description string `json:"description,omitempty"`
}

type jsonrpcRequest struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      int         `json:"id,omitempty"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params,omitempty"`
}

type jsonrpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// callID returns the id of the call that m answers, or 0. A message with a
// method is a request of the server, whose ids are its own: they may equal ours.
func (m jsonrpcResponse) callID() int {
	if m.Method != "" {
		return 0
	}
	id, _ := strconv.Atoi(string(m.ID))
	return id
}

// reply returns our answer if m is a request of the server, or nil. We offer
// servers no capabilities, so ping is the only one that succeeds.
func (m jsonrpcResponse) reply() []byte {
	switch {
	case m.Method == "" || len(m.ID) == 0:
		return nil
	case m.Method == "ping":
		return fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"result":{}}`, m.ID)
	default:
		return fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"method not found"}}`, m.ID)
	}
}

const defaultCallTimeout = 30 * time.Second

// closeGrace is how long Close waits after each step for the server to end.
const closeGrace = 2500 * time.Millisecond

// ConnectOptions carries per-server hardening for a stdio MCP connection.
type ConnectOptions struct {
	// Env is explicit environment for the server process (trusted config
	// only; {env:VAR} expansion happens in the caller for trusted sources).
	// The child still receives only allowlisted parent vars plus these
	// entries (hijack/REFLECT_* keys filtered).
	Env map[string]string
	// Timeout bounds each request when the caller context has no sooner
	// deadline. Zero means defaultCallTimeout.
	Timeout time.Duration
}

// Connect starts an MCP server process via stdio transport.
func Connect(ctx context.Context, name, command string, args ...string) (*Server, error) {
	return ConnectWithOptions(ctx, name, command, ConnectOptions{}, args...)
}

// ConnectWithOptions is Connect with per-server env/timeout hardening.
func ConnectWithOptions(ctx context.Context, name, command string, opts ConnectOptions, args ...string) (*Server, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// ctx bounds the handshake, not the session. Startup cancels its discovery
	// context as soon as tools are loaded; Close owns the child after that.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), command, args...) // #nosec G204 -- configured MCP executable; Close owns its lifetime after the handshake
	cmd.Env = reflectenv.ExtensionEnvMap(opts.Env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdout pipe: %w", err)
	}
	if startErr := procgroup.Start(cmd); startErr != nil {
		return nil, fmt.Errorf("mcp: start %s: %w", command, startErr)
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64<<10), maxMCPResponseSize)

	s := &Server{
		Name:        name,
		Command:     command,
		Args:        args,
		cmd:         cmd,
		stdin:       stdin,
		stdout:      stdout,
		reader:      scanner,
		pending:     make(map[int]chan json.RawMessage),
		pendErrors:  make(map[int]string),
		callTimeout: opts.Timeout,
	}

	// Start background reader to dispatch responses and notifications
	go s.readLoop()

	// Initialize
	_, err = s.callWithTimeout(ctx, "initialize", map[string]interface{}{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]interface{}{},
		"clientInfo":      map[string]interface{}{"name": "reflect", "version": clientVersion},
	})
	if err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("mcp: initialize: %w", err)
	}

	// Send initialized notification
	s.notify("notifications/initialized", nil)

	return s, nil
}

// readLoop reads lines from stdout and dispatches to pending request channels.
func (s *Server) readLoop() {
	for s.reader.Scan() {
		line := s.reader.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg jsonrpcResponse
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if reply := msg.reply(); reply != nil {
			go func() { _ = s.write(reply) }() // must not hold up reading
			continue
		}
		// If it has an ID, it's a response to a request
		if id := msg.callID(); id != 0 {
			s.pendMu.Lock()
			ch, ok := s.pending[id]
			if ok {
				delete(s.pending, id)
			}
			s.pendMu.Unlock()
			if ok {
				if msg.Error != nil {
					// Store error details so the caller can include them
					// in the returned error instead of a generic message.
					s.pendMu.Lock()
					s.pendErrors[id] = fmt.Sprintf("code %d: %s", msg.Error.Code, msg.Error.Message)
					s.pendMu.Unlock()
					ch <- nil // signal error via nil
				} else {
					ch <- msg.Result
				}
				close(ch)
			}
			continue
		}
		// Otherwise it's a notification — ignore for now
	}
	// Scanner done — log the cause if it was an error (e.g., oversized
	// response), then close all pending channels.
	var cause string
	if err := s.reader.Err(); err != nil && !errors.Is(err, os.ErrClosed) { // ErrClosed: Close was called
		cause = err.Error()
		if errors.Is(err, bufio.ErrTooLong) {
			cause = fmt.Sprintf("response exceeds %d byte limit", maxMCPResponseSize)
		}
		slog.Warn("mcp: stdout reader stopped", "server", s.Name, "error", err)
	}
	// The connection is permanently broken: kill the child so it cannot
	// linger in the background, and mark the server dead so new calls fail
	// fast instead of hanging until the call timeout (M7). Close() is safe
	// to race: it closes stdin and waits; killing first makes Wait return
	// immediately.
	s.deadOnce.Do(func() {
		s.dead.Store(true)
		if s.cmd != nil && s.cmd.Process != nil {
			_ = procgroup.Kill(s.cmd.Process)
			_ = s.cmd.Process.Kill()
		}
	})
	if cause != "" {
		slog.Warn("mcp: server connection lost", "server", s.Name, "cause", cause)
	}
	s.pendMu.Lock()
	s.endCause = cause
	for id, ch := range s.pending {
		close(ch)
		delete(s.pending, id)
		// Clean up pendErrors only for requests that will never be
		// answered. Entries for already-signaled requests (no longer in
		// s.pending) are left for the caller to reap.
		delete(s.pendErrors, id)
	}
	s.pendMu.Unlock()
}

// ListTools returns tools available on this MCP server.
func (s *Server) ListTools() ([]Tool, error) {
	result, err := s.call("tools/list", nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	return resp.Tools, nil
}

// ListResources returns resources available on this MCP server.
func (s *Server) ListResources() ([]Resource, error) {
	result, err := s.call("resources/list", nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Resources []Resource `json:"resources"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	return resp.Resources, nil
}

// ReadResource reads a resource from this MCP server.
func (s *Server) ReadResource(uri string) (string, error) {
	result, err := s.call("resources/read", map[string]interface{}{"uri": uri})
	if err != nil {
		return "", err
	}
	var resp struct {
		Contents []resourceContents `json:"contents"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return string(result), nil
	}
	var out string
	for _, c := range resp.Contents {
		out += c.String()
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
	}
	return strings.TrimRight(out, "\n"), nil
}

// resourceContents is the content of a resource, either text or base64.
type resourceContents struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// String returns the text, or a note that names a blob.
func (c resourceContents) String() string {
	if c.Text == "" && c.Blob != "" {
		return fmt.Sprintf("[blob resource %s, mime=%s, base64 bytes=%d]", c.URI, c.MimeType, len(c.Blob))
	}
	return c.Text
}

// CallTool invokes a tool on the MCP server.
func (s *Server) CallTool(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	result, err := s.callWithTimeout(ctx, "tools/call", map[string]interface{}{
		"name":      name,
		"arguments": args,
	})
	if err != nil {
		return "", err
	}
	return parseToolCallResult(result)
}

// parseToolCallResult decodes an MCP tools/call result into flattened text.
//
// It honors the spec's isError flag: when the remote tool reports a failure
// (isError:true), the content carries the failure detail and this returns it as
// a Go error so the agent loop surfaces it to the model — which can then
// self-correct — instead of mistaking a failure for a successful result.
// reflect's own MCP server sets this flag (internal/mcp/server.go), so the client
// must read it for symmetry. An undecodable result falls back to the raw bytes.
//
// Embedded resources count as text: that is how servers return file contents.
// Other content is named, so that the model knows about it.
func parseToolCallResult(result json.RawMessage) (string, error) {
	var resp struct {
		Content []struct {
			Type     string           `json:"type"`
			Text     string           `json:"text"`
			Data     string           `json:"data"` // image and audio, as base64
			MimeType string           `json:"mimeType"`
			URI      string           `json:"uri"` // resource_link
			Resource resourceContents `json:"resource"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return string(result), nil
	}
	var text string
	for i, c := range resp.Content {
		var item string
		switch {
		case c.Type == "text":
			item = c.Text
		case c.Type == "resource":
			item = c.Resource.String()
		case c.Type == "resource_link":
			item = fmt.Sprintf("[resource link %s]", c.URI)
		case c.Data != "":
			item = fmt.Sprintf("[%s, mime=%s, base64 bytes=%d]", c.Type, c.MimeType, len(c.Data))
		}
		// Consecutive text items are one text; anything else gets its own line.
		if item != "" && text != "" && !strings.HasSuffix(text, "\n") && (c.Type != "text" || resp.Content[i-1].Type != "text") {
			text += "\n"
		}
		text += item
	}
	if resp.IsError {
		if text == "" {
			text = "remote MCP tool reported an error"
		}
		return text, fmt.Errorf("MCP tool error: %s", text)
	}
	return text, nil
}

// Alive reports whether the stdout reader is still running. Once the
// reader has stopped (server crash, oversized response, …) the server is
// permanently dead: reusing it would fail every call, so callers that
// share servers process-wide check this before binding new tools to an
// existing connection.
func (s *Server) Alive() bool { return !s.dead.Load() }

// Close shuts down the MCP server: it closes stdin, asks the processes to end if
// they are still there after closeGrace, and kills them after another one. That
// includes the server behind a launcher such as npx.
//
// It is idempotent and safe to call concurrently: Connect's initialize-failure
// path and a manager's later cleanup may both reach Close, and closing stdin or
// calling cmd.Wait twice races. The sync.Once ensures the shutdown runs exactly
// once and every caller observes the same result. Killing the child causes
// stdout to EOF, which unblocks and terminates the readLoop goroutine.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		_ = s.stdin.Close()
		done := make(chan error, 1)
		go func() { done <- s.cmd.Wait() }()
		s.closeErr = s.waitOrStop(done)
		_ = procgroup.Kill(s.cmd.Process) // what a launcher left behind
	})
	return s.closeErr
}

func (s *Server) waitOrStop(done <-chan error) error {
	for _, stop := range []func(*os.Process) error{procgroup.Terminate, procgroup.Kill} {
		select {
		case err := <-done:
			return err
		case <-time.After(closeGrace):
			_ = stop(s.cmd.Process)
		}
	}
	_ = s.cmd.Process.Kill()
	return <-done
}

func (s *Server) call(method string, params interface{}) (json.RawMessage, error) {
	return s.callWithTimeout(context.Background(), method, params)
}

func (s *Server) callWithTimeout(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	// Fail fast once the reader has stopped (oversized response, crash):
	// a request registered now would never be answered and would hang
	// until the call timeout (M7).
	if s.dead.Load() {
		return nil, s.closedError()
	}

	// Register pending response channel
	ch := make(chan json.RawMessage, 1)
	s.pendMu.Lock()
	s.nextID++
	id := s.nextID
	s.pending[id] = ch
	s.pendMu.Unlock()
	forget := func() {
		s.pendMu.Lock()
		delete(s.pending, id)
		delete(s.pendErrors, id)
		s.pendMu.Unlock()
	}

	req := jsonrpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}
	data, _ := json.Marshal(req)

	// A server that has stopped reading blocks the write once the pipe is full.
	// Write in the background, so that the call still ends at its time limit.
	written := make(chan error, 1)
	go func() { written <- s.write(data) }()

	// Wait for response with timeout: per-server call timeout applies
	// unless the caller's context deadline is sooner.
	timeout := defaultCallTimeout
	if s.callTimeout > 0 {
		timeout = s.callTimeout
	}
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < timeout {
			timeout = remaining
		}
	}

	// Use time.NewTimer + Stop instead of time.After to avoid leaking
	// the timer in the runtime when the response arrives or ctx is
	// cancelled before the timeout fires.
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case err := <-written:
			if err != nil {
				forget()
				return nil, fmt.Errorf("write: %w", err)
			}
			written = nil // sent; now only the response counts
		case result, ok := <-ch:
			if !ok {
				return nil, s.closedError()
			}
			if result == nil {
				// Include the server's error code and message if available,
				// instead of a generic "server returned error" with no detail.
				s.pendMu.Lock()
				errMsg := s.pendErrors[id]
				delete(s.pendErrors, id)
				s.pendMu.Unlock()
				if errMsg != "" {
					return nil, fmt.Errorf("mcp: server error: %s", errMsg)
				}
				return nil, fmt.Errorf("mcp: server returned error")
			}
			return result, nil
		case <-timer.C:
			forget()
			return nil, fmt.Errorf("mcp: call %s timed out after %s", method, timeout)
		case <-ctx.Done():
			forget()
			return nil, ctx.Err()
		}
	}
}

// closedError says that the server is gone and, if known, why.
func (s *Server) closedError() error {
	s.pendMu.Lock()
	defer s.pendMu.Unlock()
	if s.endCause != "" {
		return fmt.Errorf("mcp: connection closed (server %s was stopped: %s)", s.Name, s.endCause)
	}
	return fmt.Errorf("mcp: connection closed (server %s is no longer running)", s.Name)
}

func (s *Server) notify(method string, params interface{}) {
	req := jsonrpcRequest{JSONRPC: "2.0", Method: method, Params: params}
	data, _ := json.Marshal(req)
	_ = s.write(data)
}

// write sends one message to the server.
func (s *Server) write(msg []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.stdin.Write(append(msg, '\n'))
	return err
}
