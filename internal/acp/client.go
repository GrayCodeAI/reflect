package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	reflectenv "github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

// ErrClientClosed is returned when an operation is attempted on a closed ACP client.
var ErrClientClosed = errors.New("acp: client is closed")

// PermissionRequest represents a server-initiated tool execution approval request.
type PermissionRequest struct {
	SessionID  string          `json:"sessionId"`
	ToolName   string          `json:"toolName"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	Identity   string          `json:"identity,omitempty"`
}

// Question contains the text and choices sent by a model's user-question tool.
type Question struct {
	Question      string   `json:"question"`
	Options       []string `json:"options,omitempty"`
	MultiSelect   bool     `json:"multi_select,omitempty"`
	Other         *bool    `json:"other,omitempty"`
	CancelMessage string   `json:"cancel_message,omitempty"`
}

// PromptResult represents the outcome of an ACP session/prompt execution.
type PromptResult struct {
	StopReason string `json:"stopReason,omitempty"`
	Status     string `json:"status"`
	Output     string `json:"output,omitempty"`
}

// ClientOptions configures the ACP client.
type ClientOptions struct {
	OnStructuredQuestion func(sessionID string, question Question) (string, error)
	OnQuestion           func(sessionID, question string) (string, error)
	Timeout              time.Duration
	Env                  []string
	OnUpdate             func(sessionID string, update json.RawMessage)
	OnPermissionRequest  func(req PermissionRequest) (bool, error)
}

// ClientOption is a functional option for configuring an ACP client.
type ClientOption func(*ClientOptions)

// WithTimeout sets the initialize handshake timeout.
func WithTimeout(d time.Duration) ClientOption {
	return func(o *ClientOptions) {
		o.Timeout = d
	}
}

// WithEnv sets additional environment variables for the child process.
func WithEnv(env []string) ClientOption {
	return func(o *ClientOptions) {
		o.Env = env
	}
}

// WithOnQuestion supplies the answer to a reverse session/askUser request.
func WithOnQuestion(fn func(sessionID, question string) (string, error)) ClientOption {
	return func(o *ClientOptions) { o.OnQuestion = fn }
}

// WithOnStructuredQuestion receives the full set of choices for a user question.
func WithOnStructuredQuestion(fn func(sessionID string, q Question) (string, error)) ClientOption {
	return func(o *ClientOptions) { o.OnStructuredQuestion = fn }
}

// WithOnUpdate sets a callback for server-streamed session/update notifications.
func WithOnUpdate(fn func(sessionID string, update json.RawMessage)) ClientOption {
	return func(o *ClientOptions) {
		o.OnUpdate = fn
	}
}

// WithOnPermissionRequest sets a callback for handling server-initiated tool permissions.
func WithOnPermissionRequest(fn func(req PermissionRequest) (bool, error)) ClientOption {
	return func(o *ClientOptions) {
		o.OnPermissionRequest = fn
	}
}

// Client communicates with an Agent Client Protocol (ACP) peer.
type Client struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	reader    io.Closer
	w         io.Writer
	writeGate chan struct{}
	pendMu    sync.Mutex
	pending   map[string]chan rpcMessage
	nextReqID int

	turnMu    sync.Mutex
	turns     map[string]*strings.Builder
	closeOnce sync.Once
	opts      ClientOptions
	closed    bool
	closeMu   sync.Mutex
	handlers  sync.WaitGroup
}

// Start launches an external ACP process and performs the initialize handshake.
func Start(ctx context.Context, command string, args []string, opts ...ClientOption) (*Client, error) {
	var opt ClientOptions
	opt.Timeout = 10 * time.Second
	for _, o := range opts {
		o(&opt)
	}

	cmd := exec.CommandContext(context.Background(), command, args...) // #nosec G204 -- host-configured ACP executable and argv; process lifetime is managed by Client.Close
	// The ACP peer is a host-launched subprocess: allowlisted parent env
	// inheritance (provider keys and parent REFLECT_* control vars never
	// leak), plus the host's explicit WithEnv entries after hijack
	// sanitization. Host-explicit REFLECT_* keys (e.g. sdk.Launch setting
	// REFLECT_CONFIG_DIR for a reflect subprocess) are kept — see HostEnv.
	cmd.Env = reflectenv.HostEnv(opt.Env...)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp: stdin pipe: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp: stdout pipe: %w", err)
	}

	if err := procgroup.Start(cmd); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("acp: start command: %w", err)
	}

	c := &Client{
		cmd:       cmd,
		stdin:     stdin,
		w:         stdin,
		pending:   make(map[string]chan rpcMessage),
		writeGate: make(chan struct{}, 1),
		opts:      opt,
	}

	// Start read loop
	c.handlers.Add(1)
	go func() {
		defer c.handlers.Done()
		c.readLoop(stdout)
	}()

	return c.handshake(ctx)
}

// Connect takes ownership of a stream pair without spawning a process. Supply
// closable streams so cancellation and Close can interrupt blocked I/O.
func Connect(ctx context.Context, r io.Reader, w io.Writer, opts ...ClientOption) (*Client, error) {
	var opt ClientOptions
	opt.Timeout = 10 * time.Second
	for _, o := range opts {
		o(&opt)
	}

	c := &Client{
		w:         w,
		pending:   make(map[string]chan rpcMessage),
		writeGate: make(chan struct{}, 1),
		opts:      opt,
	}

	c.stdin, _ = w.(io.WriteCloser)
	c.reader, _ = r.(io.Closer)
	c.handlers.Add(1)
	go func() {
		defer c.handlers.Done()
		c.readLoop(r)
	}()

	return c.handshake(ctx)
}

func (c *Client) handshake(ctx context.Context) (*Client, error) {
	initCtx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	stop := context.AfterFunc(initCtx, func() { _ = c.Close() })
	err := c.initialize(initCtx)
	if !stop() || err != nil {
		_ = c.Close()
		if initCtx.Err() != nil {
			err = initCtx.Err()
		}
		return nil, fmt.Errorf("acp: handshake failed: %w", err)
	}

	return c, nil
}

func (c *Client) initialize(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion": ProtocolVersion,
		"clientCapabilities": map[string]any{
			"tools": map[string]any{
				"approval": true,
			},
		},
	}
	res, err := c.call(ctx, "initialize", params)
	if err != nil {
		return err
	}
	if res.Error != nil {
		return fmt.Errorf("rpc error (%d): %s", res.Error.Code, res.Error.Message)
	}
	var init struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if json.Unmarshal(res.Result, &init) != nil || init.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("unsupported ACP protocol version %d", init.ProtocolVersion)
	}
	return nil
}

// NewSession creates a new remote ACP session.
func (c *Client) NewSession(ctx context.Context, cwd string) (string, error) {
	params := map[string]any{
		"cwd":        cwd,
		"mcpServers": []any{},
	}
	res, err := c.call(ctx, "session/new", params)
	if err != nil {
		return "", err
	}
	if res.Error != nil {
		return "", fmt.Errorf("rpc error (%d): %s", res.Error.Code, res.Error.Message)
	}

	var out struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(res.Result, &out); err != nil {
		return "", fmt.Errorf("unmarshal session/new result: %w", err)
	}
	if out.SessionID == "" {
		return "", errors.New("empty sessionId in session/new response")
	}
	return out.SessionID, nil
}

// LoadSessionResult contains the response from loading a persisted session.
type LoadSessionResult struct {
	SessionID    string `json:"sessionId"`
	Model        string `json:"model,omitempty"`
	MessageCount int    `json:"messageCount"`
	Status       string `json:"status"`
}

// SessionSummary represents a session entry returned by ListSessions.
// SessionID, CWD, Title and UpdatedAt are ACP v1's SessionInfo; the rest
// predates it.
type SessionSummary struct {
	SessionID string `json:"sessionId"`
	Title     string `json:"title,omitempty"`
	Name      string `json:"name,omitempty"`
	ID        string `json:"id"`
	Preview   string `json:"preview,omitempty"`
	CWD       string `json:"cwd"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// LoadSession opens an existing persisted session on the ACP server.
func (c *Client) LoadSession(ctx context.Context, sessionID string) (*LoadSessionResult, error) {
	params := map[string]any{
		"sessionId": sessionID,
	}
	res, err := c.call(ctx, "session/load", params)
	if err != nil {
		return nil, err
	}
	if res.Error != nil {
		return nil, fmt.Errorf("rpc error (%d): %s", res.Error.Code, res.Error.Message)
	}

	var out LoadSessionResult
	if err := json.Unmarshal(res.Result, &out); err != nil {
		return nil, fmt.Errorf("unmarshal session/load result: %w", err)
	}
	return &out, nil
}

// Prompt submits a prompt to an active ACP session and awaits the response.
func (c *Client) Prompt(ctx context.Context, sessionID, prompt string) (*PromptResult, error) {
	return c.PromptContent(ctx, sessionID, []AcpContentBlock{{Type: "text", Text: prompt}})
}

// PromptContent submits ordered ACP blocks and collects the assistant text for one turn.
func (c *Client) PromptContent(ctx context.Context, sessionID string, blocks []AcpContentBlock) (*PromptResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.turnMu.Lock()
	if c.turns[sessionID] != nil {
		c.turnMu.Unlock()
		return nil, fmt.Errorf("session %q already has an active prompt", sessionID)
	}
	if c.turns == nil {
		c.turns = make(map[string]*strings.Builder)
	}
	var output strings.Builder
	c.turns[sessionID] = &output
	c.turnMu.Unlock()
	defer func() {
		c.turnMu.Lock()
		delete(c.turns, sessionID)
		c.turnMu.Unlock()
	}()
	res, err := c.call(ctx, "session/prompt", promptParams{SessionID: sessionID, Prompt: blocks})
	if err != nil {
		return nil, err
	}
	if res.Error != nil {
		return nil, fmt.Errorf("rpc error (%d): %s", res.Error.Code, res.Error.Message)
	}
	var out PromptResult
	if err := json.Unmarshal(res.Result, &out); err != nil {
		return nil, fmt.Errorf("decode session/prompt: %w", err)
	}
	if out.Status == "" {
		switch out.StopReason {
		case "end_turn":
			out.Status = "success"
		case "cancelled":
			out.Status = "cancelled"
		case "":
			return nil, errors.New("session/prompt response missing stop reason")
		default:
			out.Status = "error"
		}
	}
	if out.Output == "" {
		c.turnMu.Lock()
		out.Output = output.String()
		c.turnMu.Unlock()
	}
	return &out, nil
}

// SessionStatus reports an active session's workspace, work mode and message count.
type SessionStatus struct {
	Model      string          `json:"model"`
	Provider   string          `json:"provider"`
	SessionID  string          `json:"sessionId"`
	WorkMode   string          `json:"workMode"`
	CWD        string          `json:"cwd"`
	Messages   int             `json:"messages"`
	AutoCommit bool            `json:"autoCommit"`
	Snapshot   json.RawMessage `json:"snapshot"`
}

func (c *Client) sessionRequest(ctx context.Context, method string, params any, result any) error {
	res, err := c.call(ctx, method, params)
	if err != nil {
		return err
	}
	if res.Error != nil {
		return fmt.Errorf("rpc error (%d): %s", res.Error.Code, res.Error.Message)
	}
	return json.Unmarshal(res.Result, result)
}

// Status reads the live Reflect session status.
func (c *Client) Status(ctx context.Context, sessionID string) (SessionStatus, error) {
	var status SessionStatus
	err := c.sessionRequest(ctx, "session/status", statusParams{SessionID: sessionID}, &status)
	return status, err
}

// SetWorkspace rebuilds an idle session's tools and prompt for the new directory.
func (c *Client) SetWorkspace(ctx context.Context, sessionID, cwd string) (string, error) {
	var result struct {
		CWD string `json:"cwd"`
	}
	err := c.sessionRequest(ctx, "session/setWorkspace", workspaceParams{SessionID: sessionID, CWD: cwd}, &result)
	return result.CWD, err
}

// Cancel requests cancellation of an in-flight prompt via session/cancel notification.
func (c *Client) Cancel(ctx context.Context, sessionID string) error {
	params := map[string]any{
		"sessionId": sessionID,
	}
	return c.notify(ctx, "session/cancel", params)
}

func (c *Client) notify(ctx context.Context, method string, params any) error {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return ErrClientClosed
	}
	c.closeMu.Unlock()

	paramsBytes, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("marshal params: %w", err)
	}

	msg := rpcMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  paramsBytes,
	}
	return c.send(ctx, msg)
}

func (c *Client) call(ctx context.Context, method string, params any) (rpcMessage, error) {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return rpcMessage{}, ErrClientClosed
	}
	c.pendMu.Lock()
	c.closeMu.Unlock()
	c.nextReqID++
	reqID := strconv.Itoa(c.nextReqID)
	respCh := make(chan rpcMessage, 1)
	c.pending[reqID] = respCh
	c.pendMu.Unlock()

	defer func() {
		c.pendMu.Lock()
		delete(c.pending, reqID)
		c.pendMu.Unlock()
	}()

	paramsBytes, err := json.Marshal(params)
	if err != nil {
		return rpcMessage{}, fmt.Errorf("marshal params: %w", err)
	}

	rawID := json.RawMessage(strconv.Quote(reqID))
	msg := rpcMessage{
		JSONRPC: "2.0",
		ID:      rawID,
		Method:  method,
		Params:  paramsBytes,
	}

	if err := c.send(ctx, msg); err != nil {
		return rpcMessage{}, err
	}

	select {
	case <-ctx.Done():
		if prompt, ok := params.(promptParams); ok {
			// Keep ownership of this session's output until the cancelled
			// response is drained. Otherwise late chunks reach the next turn.
			drainCtx, cancel := context.WithTimeout(context.Background(), c.opts.Timeout)
			defer cancel()
			if err := c.Cancel(drainCtx, prompt.SessionID); err == nil {
				select {
				case <-respCh:
				case <-drainCtx.Done():
					// An unresponsive process can no longer separate successive turns.
					_ = c.Close()
				}
			} else {
				_ = c.Close()
			}
		}
		return rpcMessage{}, ctx.Err()
	case resp, ok := <-respCh:
		if !ok {
			return rpcMessage{}, ErrClientClosed
		}
		return resp, nil
	}
}

func (c *Client) send(ctx context.Context, msg rpcMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal rpcMessage: %w", err)
	}
	data = append(data, '\n')

	select {
	case c.writeGate <- struct{}{}:
		defer func() { <-c.writeGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if c.w == nil {
		return ErrClientClosed
	}
	// A peer can consume a complete prompt before the writing goroutine gets
	// scheduled again. Interrupt the pending write and inspect its byte count
	// before deciding whether the stream is still on a frame boundary.
	type writeDeadliner interface{ SetWriteDeadline(time.Time) error }
	writer, canInterrupt := c.w.(writeDeadliner)
	written, interrupted := make(chan struct{}), make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(interrupted)
		if canInterrupt && writer.SetWriteDeadline(time.Now()) == nil {
			return
		}
		// Some supplied streams and subprocess pipes cannot set deadlines.
		// Give a completed write time to return before closing a stuck pipe.
		timer := time.NewTimer(25 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-written:
		case <-timer.C:
			_ = c.Close()
		}
	})
	n, err := c.w.Write(data)
	close(written)
	if !stop() {
		<-interrupted
		if canInterrupt {
			_ = writer.SetWriteDeadline(time.Time{})
		}
	}
	if n == len(data) {
		return err
	}
	if n != 0 {
		_ = c.Close()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return io.ErrShortWrite
	}
	return err
}

func (c *Client) readLoop(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var msg rpcMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}

		// 1. Response to a client-initiated request
		if len(msg.ID) > 0 && msg.Method == "" {
			var idStr string
			if err := json.Unmarshal(msg.ID, &idStr); err != nil {
				// Might be numeric
				var idInt int
				if errInt := json.Unmarshal(msg.ID, &idInt); errInt == nil {
					idStr = strconv.Itoa(idInt)
				}
			}

			c.pendMu.Lock()
			if ch, ok := c.pending[idStr]; ok {
				select {
				case ch <- msg:
				default:
				}
			}
			c.pendMu.Unlock()
			continue
		}

		// 2. Server-initiated notification or request
		switch msg.Method {
		case "session/update":
			var p struct {
				SessionID string          `json:"sessionId"`
				Update    json.RawMessage `json:"update"`
			}
			if err := json.Unmarshal(msg.Params, &p); err == nil {
				c.collectUpdate(p.SessionID, p.Update)
				if c.opts.OnUpdate != nil {
					c.opts.OnUpdate(p.SessionID, p.Update)
				}
			}

		case "session/askUser":
			c.handlers.Go(func() { c.handleQuestion(msg) })
		case "session/request_permission":
			c.handlers.Go(func() { c.handlePermissionRequest(msg) })
		}
	}

	// EOF / error: close pending requests
	c.closeMu.Lock()
	c.closed = true
	c.closeMu.Unlock()

	c.pendMu.Lock()
	for _, ch := range c.pending {
		close(ch)
	}
	c.pending = make(map[string]chan rpcMessage)
	c.pendMu.Unlock()
}

func (c *Client) collectUpdate(id string, raw json.RawMessage) {
	var u struct {
		Kind    string          `json:"sessionUpdate"`
		Content AcpContentBlock `json:"content"`
	}
	if json.Unmarshal(raw, &u) != nil || u.Kind != "agent_message_chunk" || u.Content.Type != "text" {
		return
	}
	c.turnMu.Lock()
	defer c.turnMu.Unlock()
	if b := c.turns[id]; b != nil {
		b.WriteString(u.Content.Text)
	}
}

func (c *Client) handlePermissionRequest(msg rpcMessage) {
	var p struct {
		PermissionRequest
		ToolCall struct {
			ID       string          `json:"toolCallId"`
			Title    string          `json:"title"`
			RawInput json.RawMessage `json:"rawInput"`
		} `json:"toolCall"`
		Options []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	decoded := json.Unmarshal(msg.Params, &p) == nil
	req := p.PermissionRequest
	req.ToolCallID = p.ToolCall.ID
	if req.Summary == "" {
		req.Summary = p.ToolCall.Title
	}
	if req.Arguments == nil {
		req.Arguments = p.ToolCall.RawInput
	}
	allowed := false
	if decoded && c.opts.OnPermissionRequest != nil {
		ok, err := c.opts.OnPermissionRequest(req)
		allowed = err == nil && ok
	}
	optionID, kind := "reject", "reject_once"
	if allowed {
		optionID, kind = "allow", "allow_once"
	}
	outcome := "selected"
	if p.Options != nil {
		optionID, outcome = "", "cancelled"
		for _, option := range p.Options {
			if option.Kind == kind && option.ID != "" {
				optionID, outcome = option.ID, "selected"
				break
			}
		}
	}
	resPayload, _ := json.Marshal(map[string]any{
		"outcome": map[string]string{
			"outcome":  outcome,
			"optionId": optionID,
		},
	})

	_ = c.send(context.Background(), rpcMessage{
		JSONRPC: "2.0",
		ID:      msg.ID,
		Result:  resPayload,
	})
}

// Close disposes the client, closing streams and terminating the child process tree if started.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.closeMu.Lock()
		c.closed = true
		c.closeMu.Unlock()
		if c.stdin != nil {
			_ = c.stdin.Close()
		}
		if c.reader != nil {
			_ = c.reader.Close()
		}
		if c.cmd != nil && c.cmd.Process != nil {
			// EOF lets Reflect flush sessions and execute plugin cleanup. A
			// hung child still has a finite shutdown window.
			reaped := make(chan struct{})
			go func() {
				_ = c.cmd.Wait()
				close(reaped)
			}()
			select {
			case <-reaped:
			case <-time.After(time.Second):
				_ = procgroup.Kill(c.cmd.Process)
				<-reaped
			}
		}
		c.pendMu.Lock()
		for _, ch := range c.pending {
			close(ch)
		}
		c.pending = make(map[string]chan rpcMessage)
		c.pendMu.Unlock()
	})
	return nil
}

func (c *Client) handleQuestion(msg rpcMessage) {
	var p struct {
		SessionID string   `json:"sessionId"`
		Question  string   `json:"question"`
		Input     Question `json:"input"`
	}
	response := rpcMessage{JSONRPC: "2.0", ID: msg.ID}
	if json.Unmarshal(msg.Params, &p) != nil || (c.opts.OnStructuredQuestion == nil && c.opts.OnQuestion == nil) {
		response.Error = &rpcError{Code: errCodeMethodNotFound, Message: "client question handler unavailable"}
	} else {
		var answer string
		var err error
		if c.opts.OnStructuredQuestion != nil {
			if p.Input.Question == "" {
				p.Input.Question = p.Question
			}
			answer, err = c.opts.OnStructuredQuestion(p.SessionID, p.Input)
		} else {
			answer, err = c.opts.OnQuestion(p.SessionID, p.Question)
		}
		if err != nil {
			response.Error = &rpcError{Code: errCodeInternal, Message: err.Error()}
		} else {
			response.Result = mustRaw(map[string]string{"answer": answer})
		}
	}
	_ = c.send(context.Background(), response)
}

// ReleaseSession closes an idle session and releases its persistence lock for other clients.
func (c *Client) ReleaseSession(ctx context.Context, sessionID string) error {
	var result struct{}
	return c.sessionRequest(ctx, "session/close", statusParams{SessionID: sessionID}, &result)
}

// SetMode selects the Reflect work mode (plan, act or review) for an active session.
func (c *Client) SetMode(ctx context.Context, sessionID, mode string) error {
	var result struct{}
	return c.sessionRequest(ctx, "session/setMode", setModeParams{SessionID: sessionID, Mode: mode}, &result)
}
