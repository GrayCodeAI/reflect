package acp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/attachment"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// liveClient is a client connected to a running server. It keeps what the
// server sends, in order, and answers its requests with answer.
type liveClient struct {
	t      *testing.T
	w      io.WriteCloser
	answer func(rpcMessage) any // nil leaves the request open

	mu      sync.Mutex
	changed chan struct{}
	got     []rpcMessage
	nextID  int
}

func connect(t *testing.T, srv *Server, answer func(rpcMessage) any) *liveClient {
	t.Helper()
	fromClient, w := io.Pipe()
	r, toClient := io.Pipe()
	c := &liveClient{t: t, w: w, answer: answer, changed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ctx, fromClient, toClient)
		_ = toClient.Close()
	}()
	go func() {
		scanner := bufio.NewScanner(r)
		scanner.Buffer(nil, 8<<20)
		for scanner.Scan() {
			var m rpcMessage
			if err := json.Unmarshal(scanner.Bytes(), &m); err != nil {
				t.Errorf("server sent %q: %v", scanner.Text(), err)
				return
			}
			c.mu.Lock()
			c.got = append(c.got, m)
			close(c.changed)
			c.changed = make(chan struct{})
			c.mu.Unlock()
			if m.Method != "" && len(m.ID) > 0 && c.answer != nil {
				if result := c.answer(m); result != nil {
					c.send(rpcMessage{JSONRPC: "2.0", ID: m.ID, Result: mustRaw(result)})
				}
			}
		}
	}()
	t.Cleanup(func() {
		_ = w.Close()
		cancel()
		select {
		case <-served:
		case <-time.After(time.Minute): // only a guard: a busy machine is slow
			t.Error("the server did not stop")
		}
	})
	return c
}

func (c *liveClient) send(m rpcMessage) {
	data, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	_, _ = c.w.Write(append(data, '\n'))
}

// begin sends a request and returns its ID.
func (c *liveClient) begin(method string, params any) int {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()
	c.send(rpcMessage{JSONRPC: "2.0", ID: mustRaw(id), Method: method, Params: mustRaw(params)})
	return id
}

// until waits for a message that fits and returns it.
func (c *liveClient) until(what string, fits func(rpcMessage) bool) rpcMessage {
	c.t.Helper()
	deadline := time.After(time.Minute)
	for {
		c.mu.Lock()
		i := slices.IndexFunc(c.got, fits)
		changed := c.changed
		got := c.got
		c.mu.Unlock()
		if i >= 0 {
			return got[i]
		}
		select {
		case <-changed:
		case <-deadline:
			c.t.Fatalf("no %s; the server sent:\n%s", what, transcript(got))
		}
	}
}

func transcript(msgs []rpcMessage) string {
	var out []byte
	for _, m := range msgs {
		out = append(append(out, mustRaw(m)...), '\n')
	}
	return string(out)
}

func (c *liveClient) reply(id int) rpcMessage {
	c.t.Helper()
	return c.until(fmt.Sprintf("reply to request %d", id), func(m rpcMessage) bool { return m.Method == "" && hasID(m, id) })
}

// do sends a request and waits for its reply.
func (c *liveClient) do(method string, params any) rpcMessage {
	c.t.Helper()
	return c.reply(c.begin(method, params))
}

// ok is do for a request that must succeed. It decodes the result into out.
func (c *liveClient) ok(method string, params, out any) {
	c.t.Helper()
	reply := c.do(method, params)
	if reply.Error != nil {
		c.t.Fatalf("%s: %+v", method, reply.Error)
	}
	if out != nil {
		if err := json.Unmarshal(reply.Result, out); err != nil {
			c.t.Fatalf("%s returned %s: %v", method, reply.Result, err)
		}
	}
}

func (c *liveClient) newSession(cwd string) string {
	c.t.Helper()
	var got struct{ SessionID string }
	c.ok("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}}, &got)
	return got.SessionID
}

func promptOf(session, text string) map[string]any {
	return map[string]any{"sessionId": session, "prompt": []any{map[string]any{"type": "text", "text": text}}}
}

// prompt runs a turn and returns its stop reason.
func (c *liveClient) prompt(session, text string) string {
	c.t.Helper()
	var got struct{ StopReason string }
	c.ok("session/prompt", promptOf(session, text), &got)
	return got.StopReason
}

func (c *liveClient) messages() []rpcMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got)
}

// updates are the updates of the named kinds, in order.
func (c *liveClient) updates(kinds ...string) []map[string]any {
	c.t.Helper()
	var out []map[string]any
	for _, u := range updates(c.t, c.messages()) {
		if slices.Contains(kinds, u["sessionUpdate"].(string)) {
			out = append(out, u)
		}
	}
	return out
}

// updated waits for an update that fits.
func (c *liveClient) updated(what string, fits func(map[string]any) bool) map[string]any {
	c.t.Helper()
	var found map[string]any
	c.until(what, func(m rpcMessage) bool {
		for _, u := range updates(c.t, []rpcMessage{m}) {
			if fits(u) {
				found = u
				return true
			}
		}
		return false
	})
	return found
}

// says and calls are model answers.
func says(text string) []types.RelayStreamEvent {
	return []types.RelayStreamEvent{{Type: "content", Content: text}, {Type: "done", StopReason: "end_turn"}}
}

func calls(id, name string, args map[string]any) []types.RelayStreamEvent {
	return []types.RelayStreamEvent{
		{Type: "tool_call", ToolCall: &types.ToolCall{ID: id, Name: name, Arguments: args}},
		{Type: "done", StopReason: "tool_use"},
	}
}

// modelScript answers model calls in order and says what each was asked with.
// A turn can wait for gate.
type modelScript struct {
	mu    sync.Mutex
	turns [][]types.RelayStreamEvent
	asked []types.ChatOptions
	seen  [][]types.RelayMessage
	// wait is called before each answer with its number, from 0.
	wait func(ctx context.Context, n int)
}

func (m *modelScript) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	return nil, fmt.Errorf("not scripted")
}

func (m *modelScript) StreamChatContinue(ctx context.Context, msgs []types.RelayMessage, opts types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	m.mu.Lock()
	n := len(m.asked)
	m.asked = append(m.asked, opts)
	m.seen = append(m.seen, msgs)
	turn := m.turns[min(n, len(m.turns)-1)]
	wait := m.wait
	m.mu.Unlock()
	if wait != nil {
		wait(ctx, n)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ch := make(chan types.RelayStreamEvent, len(turn))
	for _, ev := range turn {
		ch <- ev
	}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func (m *modelScript) ManagesResilience() bool { return true }

func (m *modelScript) requests() []types.ChatOptions {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.asked)
}

var _ engine.ChatClient = (*modelScript)(nil)

// One message can't end the server: a prompt may carry several big pictures,
// and one that is too long is refused.
func TestABigMessageDoesNotEndTheServer(t *testing.T) {
	limits := attachment.DefaultLimits()
	if most := base64.StdEncoding.EncodedLen(limits.MaxImagesPerMessage*limits.MaxImageBytes) + 8<<20; most > maxMessageBytes {
		t.Errorf("a prompt may take %d bytes, but the server reads only %d", most, maxMessageBytes)
	}
	c := connect(t, durableServer(t, nil), nil)
	long := func(bytes int) map[string]any { return map[string]any{"text": strings.Repeat("a", bytes)} }
	if reply := c.do("no/such/method", long(9<<20)); reply.Error == nil || reply.Error.Code != errCodeMethodNotFound {
		t.Errorf("9 MiB: %+v", reply.Error)
	}
	if reply := c.do("session/prompt", long(maxMessageBytes)); reply.Error == nil || reply.Error.Code != errCodeInvalidRequest {
		t.Errorf("over the limit: %+v", reply.Error)
	}
	c.ok("session/new", map[string]any{"cwd": t.TempDir()}, nil)
}

func TestMessageID(t *testing.T) {
	for start, want := range map[string]string{
		`{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"prompt":[{"da`: "7",
		`{"id":"a","jsonrpc":"2.0"`:             `"a"`,
		`{"method":"session/prompt","params":{`: "null",
		`[1`:                                    "null",
		``:                                      "null",
	} {
		if got := messageID([]byte(start)); string(got) != want {
			t.Errorf("%s: ID %s, want %s", start, got, want)
		}
	}
}
