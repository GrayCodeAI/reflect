package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/streaming"
	reflectsession "github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/testutil"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// seedDaemonSession creates the durable session record handleChat loads
// when a chat request names an explicit session_id (an unknown explicit ID
// is a 404 by design).
func seedDaemonSession(t *testing.T, id string) {
	t.Helper()
	record := &reflectsession.Session{
		ID:        id,
		Model:     "test-model",
		CWD:       t.TempDir(),
		CreatedAt: time.Now(),
	}
	if err := reflectsession.Save(record); err != nil {
		t.Fatal(err)
	}
}

// echoClient blocks its first model call until release is closed, then
// echoes the last user message. It lets a test queue follow-up/enqueue
// prompts on the live generation before the primary turn completes — the
// exact interleaving the run-end drain exists for.
type echoClient struct {
	release     chan struct{}
	started     chan struct{}
	startedOnce sync.Once
	calls       atomic.Int32
}

func (c *echoClient) gate(ctx context.Context) error {
	if c.calls.Add(1) == 1 {
		c.startedOnce.Do(func() { close(c.started) })
		select {
		case <-c.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func echoLastUser(messages []types.RelayMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" && messages[i].Content != "" {
			return messages[i].Content
		}
	}
	return ""
}

func (c *echoClient) Chat(ctx context.Context, messages []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	if err := c.gate(ctx); err != nil {
		return nil, err
	}
	return &types.RelayResponse{
		Content:      "echo:" + echoLastUser(messages),
		FinishReason: "end_turn",
		Usage:        &types.RelayUsage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
	}, nil
}

func (c *echoClient) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	if err := c.gate(ctx); err != nil {
		return nil, err
	}
	ch := make(chan types.RelayStreamEvent, 5)
	ch <- types.RelayStreamEvent{Type: "content", Content: "echo:" + echoLastUser(messages)}
	ch <- types.RelayStreamEvent{Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2}}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func followUpTestFactory(client *echoClient, captured chan<- *engine.Session) SessionFactory {
	return func(_ ChatRequest) (*engine.Session, error) {
		sess := engine.NewSessionWithClient(client, "test-provider", "test-model", "test system prompt", nil, false)
		if err := sess.SetMaxTurns(1); err != nil {
			return nil, err
		}
		select {
		case captured <- sess:
		default:
		}
		return sess, nil
	}
}

type chatOutcome struct {
	status int
	chat   ChatResponse
	body   string
	err    error
}

func postChatAsync(addr string, req ChatRequest) <-chan chatOutcome {
	out := make(chan chatOutcome, 1)
	go func() {
		body, _ := json.Marshal(req)
		httpReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+addr+"/v1/chat", bytes.NewReader(body))
		if err != nil {
			out <- chatOutcome{err: err}
			return
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			out <- chatOutcome{err: err}
			return
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		var chat ChatResponse
		if resp.StatusCode == http.StatusOK {
			_ = json.Unmarshal(data, &chat)
		}
		out <- chatOutcome{status: resp.StatusCode, chat: chat, body: string(data)}
	}()
	return out
}

func awaitChat(t *testing.T, done <-chan chatOutcome) chatOutcome {
	t.Helper()
	select {
	case outcome := <-done:
		if outcome.err != nil {
			t.Fatalf("chat request: %v", outcome.err)
		}
		return outcome
	case <-time.After(15 * time.Second):
		t.Fatal("chat request did not complete after release")
		return chatOutcome{}
	}
}

func waitGenerationStarted(t *testing.T, client *echoClient, done <-chan chatOutcome) {
	t.Helper()
	select {
	case <-client.started:
	case outcome := <-done:
		t.Fatalf("chat completed before reaching the model client: status=%d body=%q err=%v", outcome.status, outcome.body, outcome.err)
	case <-time.After(15 * time.Second):
		t.Fatal("generation never reached the model client")
	}
}

func postQueuedMessage(t *testing.T, addr, sessionID, route, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://"+addr+"/v1/sessions/"+sessionID+"/"+route, bytes.NewBufferString(body))
	if err != nil {
		t.Fatalf("new queued-message request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/sessions/%s/%s: %v", sessionID, route, err)
	}
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return string(data)
}

// A follow-up queued via POST /v1/sessions/{id}/follow-up during the
// primary generation is delivered exactly once as the next turn at run
// end, inside the same chat response. After the generation ends the
// producer 404s (steer parity).
func TestDaemon_FollowUpEndpointQueuesAndDrainsAfterRun(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	seedDaemonSession(t, "fu-sess-1")
	client := &echoClient{release: make(chan struct{}), started: make(chan struct{})}
	captured := make(chan *engine.Session, 1)
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, followUpTestFactory(client, captured))
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	done := postChatAsync(addr, ChatRequest{Prompt: "first turn", SessionID: "fu-sess-1"})
	waitGenerationStarted(t, client, done)

	resp := postQueuedMessage(t, addr, "fu-sess-1", "follow-up", `{"message":"second turn"}`)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("follow-up POST = %d (%s), want 202", resp.StatusCode, body)
	}
	var queued map[string]any
	if err := json.Unmarshal([]byte(body), &queued); err != nil {
		t.Fatalf("decode follow-up response %q: %v", body, err)
	}
	if queued["follow_up_queued"] != true || queued["mode"] != "follow_up" {
		t.Fatalf("follow-up response = %v, want follow_up_queued=true mode=follow_up", queued)
	}
	if id, _ := queued["id"].(string); id == "" {
		t.Fatalf("follow-up response = %v, want non-empty queue id", queued)
	}

	close(client.release)
	outcome := awaitChat(t, done)
	if outcome.status != http.StatusOK {
		t.Fatalf("chat status = %d, want 200", outcome.status)
	}
	first := strings.Index(outcome.chat.Response, "echo:first turn")
	second := strings.Index(outcome.chat.Response, "echo:second turn")
	if first < 0 || second < 0 || second < first {
		t.Fatalf("chat response %q must contain first turn then follow-up turn, in order", outcome.chat.Response)
	}
	if n := strings.Count(outcome.chat.Response, "echo:second turn"); n != 1 {
		t.Fatalf("follow-up delivered %d times, want exactly once (response %q)", n, outcome.chat.Response)
	}

	sess := <-captured
	if got := sess.DrainFollowUps(); len(got) != 0 {
		t.Fatalf("follow-ups must be fully drained after run end, second drain = %v", got)
	}
	if pq := sess.PromptQueue(); pq != nil {
		if rest := pq.DrainMode(engine.QueueEnqueue); len(rest) != 0 {
			t.Fatalf("enqueue lane must be empty after run end, got %v", rest)
		}
	}
	if sq := sess.Persistence().Steering(); sq != nil && sq.HasPending() {
		t.Fatal("steering-lane follow-up copy must be dropped by the run-end drain")
	}

	// Generation over: the producer 404s like steer.
	resp = postQueuedMessage(t, addr, "fu-sess-1", "follow-up", `{"message":"too late"}`)
	_ = readBody(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("follow-up after generation ended = %d, want 404", resp.StatusCode)
	}
}

// The enqueue lane drains FIFO as successive prompts after the run: two
// enqueued prompts (one via the follow-up route with mode=enqueue, one via
// the steer route with mode=enqueue) run in queue order, exactly once
// each.
func TestDaemon_EnqueueLaneDrainsFIFOAfterRun(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	seedDaemonSession(t, "enq-sess-1")
	client := &echoClient{release: make(chan struct{}), started: make(chan struct{})}
	captured := make(chan *engine.Session, 1)
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, followUpTestFactory(client, captured))
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	done := postChatAsync(addr, ChatRequest{Prompt: "start here", SessionID: "enq-sess-1"})
	waitGenerationStarted(t, client, done)

	resp := postQueuedMessage(t, addr, "enq-sess-1", "follow-up", `{"message":"enqueue one","mode":"enqueue"}`)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusAccepted || !strings.Contains(body, `"enqueued":true`) {
		t.Fatalf("enqueue via follow-up route = %d (%s), want 202 enqueued", resp.StatusCode, body)
	}
	resp = postQueuedMessage(t, addr, "enq-sess-1", "steer", `{"message":"enqueue two","mode":"enqueue"}`)
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusAccepted || !strings.Contains(body, `"enqueued":true`) {
		t.Fatalf("enqueue via steer route = %d (%s), want 202 enqueued", resp.StatusCode, body)
	}

	close(client.release)
	outcome := awaitChat(t, done)
	if outcome.status != http.StatusOK {
		t.Fatalf("chat status = %d, want 200", outcome.status)
	}
	start := strings.Index(outcome.chat.Response, "echo:start here")
	one := strings.Index(outcome.chat.Response, "echo:enqueue one")
	two := strings.Index(outcome.chat.Response, "echo:enqueue two")
	if start < 0 || one < start || two < one {
		t.Fatalf("chat response %q must run start, enqueue one, enqueue two in FIFO order", outcome.chat.Response)
	}
	for _, want := range []string{"echo:enqueue one", "echo:enqueue two"} {
		if n := strings.Count(outcome.chat.Response, want); n != 1 {
			t.Fatalf("%s delivered %d times, want exactly once (response %q)", want, n, outcome.chat.Response)
		}
	}

	sess := <-captured
	if pq := sess.PromptQueue(); pq != nil && pq.Len() != 0 {
		t.Fatalf("prompt queue must be empty after drain, len=%d", pq.Len())
	}
}

// REFLECT_QUEUE_MODES=0 (legacy): follow_up/enqueue producers are rejected
// with 409 queue_modes_disabled and queue nothing, while classic steer
// keeps working.
func TestDaemon_FollowUpLegacyQueueModesRejected(t *testing.T) {
	t.Setenv("REFLECT_QUEUE_MODES", "0")
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, daemonTestSessionFactory(nil))
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	sess := engine.NewSessionWithClient(engine.NewMockClientForTest(), "test-provider", "test-model", "sys", nil, false)
	srv.registerLiveSession("legacy-1", sess)
	sq := streaming.NewSteeringQueue()
	srv.registerSteerer("legacy-1", sq)

	resp := postQueuedMessage(t, addr, "legacy-1", "follow-up", `{"message":"later please"}`)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("legacy follow-up = %d (%s), want 409", resp.StatusCode, body)
	}
	if !strings.Contains(body, "queue_modes_disabled") || !strings.Contains(body, "REFLECT_QUEUE_MODES=0") {
		t.Fatalf("legacy rejection body = %s, want queue_modes_disabled naming the kill switch", body)
	}
	if got := sess.DrainFollowUps(); len(got) != 0 {
		t.Fatalf("rejected follow-up must queue nothing, drained %v", got)
	}
	if pq := sess.PromptQueue(); pq != nil && pq.Len() != 0 {
		t.Fatalf("rejected follow-up must leave the prompt queue empty, len=%d", pq.Len())
	}

	resp = postQueuedMessage(t, addr, "legacy-1", "steer", `{"message":"guide now"}`)
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"steered":true`) {
		t.Fatalf("legacy steer = %d (%s), want 200 steered", resp.StatusCode, body)
	}
	drained := sq.Drain()
	if len(drained) != 1 || drained[0].Content != "guide now" {
		t.Fatalf("legacy steer queue = %+v, want one guidance message", drained)
	}
}

// Auth, wrong-method, invalid-mode, and unknown-session handling on the
// follow-up route, with recorder requests so no side effect slips through.
func TestDaemon_FollowUpEndpointAuthMethodAndValidation(t *testing.T) {
	srv := New(Config{APIKey: "secret"}, nil)
	sess := engine.NewSessionWithClient(engine.NewMockClientForTest(), "test-provider", "test-model", "sys", nil, false)
	srv.registerLiveSession("auth-sess-1", sess)

	serve := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if auth {
			req.Header.Set("Authorization", "Bearer secret")
		}
		rec := httptest.NewRecorder()
		srv.relay.ServeHTTP(rec, req)
		return rec
	}

	// Unauthorized: rejected before any queueing side effect.
	rec := serve(http.MethodPost, "/v1/sessions/auth-sess-1/follow-up", `{"message":"x"}`, false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated follow-up = %d, want 401", rec.Code)
	}
	if got := sess.DrainFollowUps(); len(got) != 0 {
		t.Fatalf("unauthorized follow-up must queue nothing, drained %v", got)
	}

	// Wrong method on the route.
	rec = serve(http.MethodGet, "/v1/sessions/auth-sess-1/follow-up", "", true)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET follow-up = %d, want 405", rec.Code)
	}

	// Unknown mode value.
	rec = serve(http.MethodPost, "/v1/sessions/auth-sess-1/follow-up", `{"message":"x","mode":"bogus"}`, true)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_mode") {
		t.Fatalf("bogus mode = %d (%s), want 400 invalid_mode", rec.Code, rec.Body.String())
	}

	// No active generation.
	rec = serve(http.MethodPost, "/v1/sessions/never-seen/follow-up", `{"message":"x"}`, true)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("follow-up for unknown session = %d, want 404", rec.Code)
	}

	if pq := sess.PromptQueue(); pq != nil && pq.Len() != 0 {
		t.Fatalf("rejected requests must queue nothing, prompt queue len=%d", pq.Len())
	}
}
