package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/testutil"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// stalledStreamClient streams half an answer and then stays silent until its
// context ends, like a model that is still working when the user cancels.
type stalledStreamClient struct{ started chan struct{} }

func (c stalledStreamClient) Chat(ctx context.Context, _ []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (c stalledStreamClient) StreamChatContinue(ctx context.Context, _ []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	ch := make(chan types.RelayStreamEvent, 1)
	ch <- types.RelayStreamEvent{Type: "content", Content: "half an ans"}
	close(c.started)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return &types.StreamResult{Events: ch}, nil
}

// api/openapi.yaml: stop_reason is "absent when it finished" and "cancelled"
// after POST /v1/cancel, in the JSON body and in the SSE done event alike.
func TestDaemon_CancelledRunIsNotReportedAsFinished(t *testing.T) {
	for name, post := range map[string]func(string, ChatRequest) <-chan chatOutcome{
		"json": postChatAsync,
		"sse":  postChatSSEAsync,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			seedDaemonSession(t, "cancel-run")
			client := stalledStreamClient{started: make(chan struct{})}
			srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, func(ChatRequest) (*engine.Session, error) {
				return engine.NewSessionWithClient(client, "test-provider", "test-model", "test system prompt", nil, false), nil
			})
			addr := startTestDaemon(t, srv)
			defer srv.Stop(context.Background())

			done := post(addr, ChatRequest{Prompt: "long task", SessionID: "cancel-run"})
			select {
			case <-client.started:
			case <-time.After(15 * time.Second):
				t.Fatal("generation never started")
			}
			resp := postCancel(t, addr, `{"session_id":"cancel-run"}`)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("cancel status = %d", resp.StatusCode)
			}

			outcome := awaitChat(t, done)
			if !strings.Contains(outcome.body, `"stop_reason":"cancelled"`) {
				t.Fatalf("cancelled run looks finished: status=%d body=%s", outcome.status, outcome.body)
			}
		})
	}
}
