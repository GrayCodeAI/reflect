package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/testutil"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// lsClient calls LS in every answer.
type lsClient struct{ calls atomic.Int32 }

func (*lsClient) ManagesResilience() bool { return true }

func (*lsClient) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	return nil, errors.New("not scripted")
}

func (c *lsClient) StreamChatContinue(context.Context, []types.RelayMessage, types.ChatOptions, types.ContinuationConfig) (*types.StreamResult, error) {
	id := string(rune('a' + c.calls.Add(1) - 1))
	ch := make(chan types.RelayStreamEvent, 2)
	ch <- types.RelayStreamEvent{Type: "tool_call", ToolCall: &types.ToolCall{ID: id, Name: "LS", Arguments: map[string]any{}}}
	ch <- types.RelayStreamEvent{Type: "done", StopReason: "tool_use"}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

// leavingLS makes the client leave during its third run, and keeps what a kill
// at that moment would leave behind.
type leavingLS struct {
	runs    atomic.Int32
	leave   func()
	crashed atomic.Pointer[session.Session]
}

func (*leavingLS) Name() string               { return "LS" }
func (*leavingLS) Description() string        { return "test tool" }
func (*leavingLS) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (l *leavingLS) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	if l.runs.Add(1) == 3 {
		crashed, err := session.RecoverFromWAL("tab")
		if err != nil {
			return "", err
		}
		l.crashed.Store(crashed)
		l.leave()
		<-ctx.Done()
		return "", ctx.Err()
	}
	return "app.go", nil
}

func steps(s *session.Session) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, msg := range s.Messages {
		line := msg.Role
		for _, call := range msg.ToolUse {
			line += " calls " + call.ID
		}
		for _, result := range msg.ToolResults {
			line += " result " + result.ToolUseID
		}
		if line == msg.Role {
			line += " " + msg.Content
		}
		out = append(out, line)
	}
	return out
}

// Closing the browser tab ends the turn. What it did before that has changed
// the project, so it belongs in the conversation.
func TestDisconnectKeepsWhatTheTurnDid(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	ls := &leavingLS{leave: leave}
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, func(ChatRequest) (*engine.Session, error) {
		sess := engine.NewSessionWithClient(&lsClient{}, "test", "model", "system", tool.NewRegistry(ls), false)
		sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
		return sess, nil
	})
	srv.maxAutonomy = safety.AutonomyYOLO
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	if err := session.Save(&session.Session{ID: "tab", Messages: []session.Message{{Role: "user", Content: "hello"}, {Role: "assistant", Content: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/v1/chat", strings.NewReader(`{"session_id":"tab","prompt":"look around"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat: %s", resp.Status)
	}
	<-ctx.Done()

	want := []string{"user hello", "assistant hi", "user look around", "assistant calls a", "user result a", "assistant calls b", "user result b", "assistant calls c", "user result c"}
	if got, want := steps(ls.crashed.Load()), want[:len(want)-1]; !slices.Equal(got, want) {
		t.Errorf("a killed daemon leaves %q, want %q", got, want)
	}
	var got []string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		// The turn is over when its lock is free.
		lock, err := session.AcquireExistingLock("tab")
		if err != nil {
			continue
		}
		saved, err := session.Load("tab")
		lock.Release()
		if err != nil {
			t.Fatal(err)
		}
		got = steps(saved)
		break
	}
	if !slices.Equal(got, want) {
		t.Errorf("after the client left the session has %q, want %q", got, want)
	}
}
