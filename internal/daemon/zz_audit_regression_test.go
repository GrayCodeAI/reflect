package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/testutil"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type auditErrStreamClient struct{}

func (auditErrStreamClient) Chat(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions) (*types.RelayResponse, error) {
	return &types.RelayResponse{Content: "mock", FinishReason: "end_turn"}, nil
}

func (auditErrStreamClient) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, cfg types.ContinuationConfig) (*types.StreamResult, error) {
	ch := make(chan types.RelayStreamEvent, 2)
	ch <- types.RelayStreamEvent{Type: "content", Content: "partial"}
	ch <- types.RelayStreamEvent{Type: "error", Error: "boom: generation failed"}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func TestRegressionChatErrorReportedAsFailureJSON(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	factory := func(req ChatRequest) (*engine.Session, error) {
		sess := engine.NewSessionWithClient(
			auditErrStreamClient{},
			"test-provider",
			"test-model",
			"test system prompt",
			nil,
			false,
		)
		if err := sess.SetMaxTurns(1); err != nil {
			return nil, err
		}
		return sess, nil
	}
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, factory)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	body, _ := json.Marshal(ChatRequest{Prompt: "fail please"})
	resp, err := http.Post("http://"+addr+"/v1/chat", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("chat error reported as success: status=%d body=%s", resp.StatusCode, respBody)
	}
	var er ErrorResponse
	if err := json.Unmarshal(respBody, &er); err != nil {
		t.Fatalf("decode error response: %v body=%s", err, respBody)
	}
	if er.Error == "" || !bytes.Contains(respBody, []byte("boom")) {
		t.Fatalf("missing error detail: %+v body=%s", er, respBody)
	}
}

func TestRegressionChatErrorReportedAsFailureSSE(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	factory := func(req ChatRequest) (*engine.Session, error) {
		sess := engine.NewSessionWithClient(
			auditErrStreamClient{},
			"test-provider",
			"test-model",
			"test system prompt",
			nil,
			false,
		)
		if err := sess.SetMaxTurns(1); err != nil {
			return nil, err
		}
		return sess, nil
	}
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, factory)
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	body, _ := json.Marshal(ChatRequest{Prompt: "fail please"})
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/chat", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if !bytes.Contains(respBody, []byte("event: error")) || !bytes.Contains(respBody, []byte("boom")) {
		t.Fatalf("SSE missing error event: %s", respBody)
	}
	if bytes.Contains(respBody, []byte("event: done")) {
		t.Fatalf("SSE reported done on error: %s", respBody)
	}
}
