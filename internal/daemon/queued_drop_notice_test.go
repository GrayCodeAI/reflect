package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/testutil"
)

// queueFollowUpPrompts queues total follow-up prompts
// ("<prefix>-01"..) on the live generation. The first httpN go
// through the HTTP producer route (asserting the usual 202); the
// remainder are queued with sess.FollowUp — the identical call the
// handler makes — because the route's per-IP rate limiter burst (4)
// would otherwise 429 the bulk queueing for a reason unrelated to
// the queued-turn cap under test.
func queueFollowUpPrompts(t *testing.T, addr, sessionID string, sess *engine.Session, prefix string, httpN, total int) {
	t.Helper()
	for i := 1; i <= total; i++ {
		msg := fmt.Sprintf("%s-%02d", prefix, i)
		if i <= httpN {
			resp := postQueuedMessage(t, addr, sessionID, "follow-up",
				fmt.Sprintf(`{"message":%q}`, msg))
			body := readBody(t, resp)
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf("queue %q = %d (%s), want 202", msg, resp.StatusCode, body)
			}
			continue
		}
		if id := sess.FollowUp(msg); id == "" {
			t.Fatalf("queue %q directly on the live session returned no id", msg)
		}
	}
}

// guardEchoRelease returns an idempotent release of the blocking
// echo client. Deferred right after the srv.Stop defer (so it runs
// first), it ensures a failed assertion before the explicit release
// still unblocks the primary generation instead of deadlocking Stop.
func guardEchoRelease(client *echoClient) func() {
	released := false
	return func() {
		if !released {
			close(client.release)
			released = true
		}
	}
}

// postChatSSEAsync POSTs /v1/chat with Accept: text/event-stream in
// the background and delivers the full SSE body when the stream ends.
func postChatSSEAsync(addr string, req ChatRequest) <-chan chatOutcome {
	out := make(chan chatOutcome, 1)
	go func() {
		body, _ := json.Marshal(req)
		httpReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+addr+"/v1/chat", bytes.NewReader(body))
		if err != nil {
			out <- chatOutcome{err: err}
			return
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			out <- chatOutcome{err: err}
			return
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		out <- chatOutcome{status: resp.StatusCode, body: string(data)}
	}()
	return out
}

// Queueing more prompts than the per-request cap (8) delivers exactly
// 8 and emits one drop notice naming the dropped count — on the
// buffered path as ChatResponse metadata, with the response itself
// still a 200 success and no dropped prompt text anywhere.
func TestDaemon_QueuedCapDropNoticeBuffered(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	seedDaemonSession(t, "cap-buffered-1")
	client := &echoClient{release: make(chan struct{}), started: make(chan struct{})}
	captured := make(chan *engine.Session, 1)
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, followUpTestFactory(client, captured))
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())
	release := guardEchoRelease(client)
	defer release()

	done := postChatAsync(addr, ChatRequest{Prompt: "first turn", SessionID: "cap-buffered-1"})
	waitGenerationStarted(t, client, done)
	liveSess := <-captured
	queueFollowUpPrompts(t, addr, "cap-buffered-1", liveSess, "queued", 2, 10)

	release()
	outcome := awaitChat(t, done)
	if outcome.status != http.StatusOK {
		t.Fatalf("chat status = %d (%s), want 200 — a cap drop must not fail the delivered response", outcome.status, outcome.body)
	}
	for i := 1; i <= 8; i++ {
		want := fmt.Sprintf("echo:queued-%02d", i)
		if n := strings.Count(outcome.chat.Response, want); n != 1 {
			t.Fatalf("%s delivered %d times, want exactly once (response %q)", want, n, outcome.chat.Response)
		}
	}
	for _, dropped := range []string{"queued-09", "queued-10"} {
		if strings.Contains(outcome.body, dropped) {
			t.Fatalf("dropped prompt %q leaked into the response/notice (count only, no prompt content): %s", dropped, outcome.body)
		}
	}
	if outcome.chat.DroppedQueuedPrompts != 2 {
		t.Fatalf("DroppedQueuedPrompts = %d, want 2 (body %s)", outcome.chat.DroppedQueuedPrompts, outcome.body)
	}
	if !strings.Contains(outcome.chat.Notice, "dropped 2 queued prompt(s)") ||
		!strings.Contains(outcome.chat.Notice, "cap 8") {
		t.Fatalf("Notice = %q, want it to name the dropped count and the cap", outcome.chat.Notice)
	}
	if n := strings.Count(outcome.body, `"dropped_queued_prompts":2`); n != 1 {
		t.Fatalf("dropped_queued_prompts key appears %d times, want exactly one notice (body %s)", n, outcome.body)
	}
}

// The SSE path gets one framed `event: notice` (single-line JSON
// data) before the usual `event: done`; no `event: error` appears
// and framing stays intact frame-by-frame.
func TestDaemon_QueuedCapDropNoticeSSE(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	seedDaemonSession(t, "cap-sse-1")
	client := &echoClient{release: make(chan struct{}), started: make(chan struct{})}
	captured := make(chan *engine.Session, 1)
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, followUpTestFactory(client, captured))
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())
	release := guardEchoRelease(client)
	defer release()

	done := postChatSSEAsync(addr, ChatRequest{Prompt: "first turn", SessionID: "cap-sse-1"})
	waitGenerationStarted(t, client, done)
	liveSess := <-captured
	queueFollowUpPrompts(t, addr, "cap-sse-1", liveSess, "queued", 2, 10)

	release()
	outcome := awaitChat(t, done)
	if outcome.status != http.StatusOK {
		t.Fatalf("chat SSE status = %d, want 200 (body %s)", outcome.status, outcome.body)
	}
	body := outcome.body
	if n := strings.Count(body, "event: notice"); n != 1 {
		t.Fatalf("notice frames = %d, want exactly one (body %s)", n, body)
	}
	if !strings.Contains(body, `"dropped_queued_prompts":2`) ||
		!strings.Contains(body, "queued-prompt cap reached: dropped 2 queued prompt(s)") {
		t.Fatalf("notice frame missing dropped count/message (body %s)", body)
	}
	if !strings.Contains(body, "event: done") {
		t.Fatalf("SSE missing terminal done frame after notice (body %s)", body)
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("cap drop must not surface as an error event (body %s)", body)
	}
	for i := 1; i <= 8; i++ {
		want := fmt.Sprintf("echo:queued-%02d", i)
		if n := strings.Count(body, want); n != 1 {
			t.Fatalf("%s delivered %d times, want exactly once (body %s)", want, n, body)
		}
	}
	for _, dropped := range []string{"queued-09", "queued-10"} {
		if strings.Contains(body, dropped) {
			t.Fatalf("dropped prompt %q leaked into the SSE stream (body %s)", dropped, body)
		}
	}
	// Framing: every blank-line-separated frame is event:/data: lines.
	for _, frame := range strings.Split(strings.TrimRight(body, "\n"), "\n\n") {
		if strings.TrimSpace(frame) == "" {
			continue
		}
		for _, line := range strings.Split(frame, "\n") {
			if !strings.HasPrefix(line, "data:") && !strings.HasPrefix(line, "event:") {
				t.Fatalf("malformed SSE line %q in frame %q (body %s)", line, frame, body)
			}
		}
	}
}

// Under the cap nothing is dropped and no notice appears anywhere.
func TestDaemon_QueuedUnderCapNoNotice(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	seedDaemonSession(t, "under-cap-1")
	client := &echoClient{release: make(chan struct{}), started: make(chan struct{})}
	captured := make(chan *engine.Session, 1)
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, followUpTestFactory(client, captured))
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())
	release := guardEchoRelease(client)
	defer release()

	done := postChatAsync(addr, ChatRequest{Prompt: "first turn", SessionID: "under-cap-1"})
	waitGenerationStarted(t, client, done)
	liveSess := <-captured
	queueFollowUpPrompts(t, addr, "under-cap-1", liveSess, "queued", 2, 2)

	release()
	outcome := awaitChat(t, done)
	if outcome.status != http.StatusOK {
		t.Fatalf("chat status = %d (%s), want 200", outcome.status, outcome.body)
	}
	for _, want := range []string{"echo:queued-01", "echo:queued-02"} {
		if n := strings.Count(outcome.chat.Response, want); n != 1 {
			t.Fatalf("%s delivered %d times, want exactly once (response %q)", want, n, outcome.chat.Response)
		}
	}
	if outcome.chat.DroppedQueuedPrompts != 0 || outcome.chat.Notice != "" {
		t.Fatalf("under-cap notice = %d/%q, want none", outcome.chat.DroppedQueuedPrompts, outcome.chat.Notice)
	}
	if strings.Contains(outcome.body, "dropped_queued_prompts") || strings.Contains(outcome.body, "queued-prompt cap") {
		t.Fatalf("under-cap response carries a drop notice: %s", outcome.body)
	}
}

// Legacy REFLECT_QUEUE_MODES=0: the merged stream returns after the
// primary generation without delivering queued prompts and without
// any notice (producers are rejected 409 there; direct queueing is
// left to the legacy engine paths, unchanged).
func TestDaemon_QueuedLegacyModeNoNotice(t *testing.T) {
	t.Setenv("REFLECT_QUEUE_MODES", "0")
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	client := &echoClient{release: make(chan struct{}), started: make(chan struct{})}
	close(client.release)
	sess := engine.NewSessionWithClient(client, "test-provider", "test-model", "test system prompt", nil, false)
	if err := sess.SetMaxTurns(1); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 10; i++ {
		if id := sess.FollowUp(fmt.Sprintf("legacy-%02d", i)); id == "" {
			t.Fatalf("queueing legacy-%02d returned no id", i)
		}
	}
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, nil)
	srv.registerLiveSession("legacy-cap-1", sess)

	first := make(chan engine.StreamEvent, 2)
	first <- engine.StreamEvent{Type: "content", Content: "echo:first turn"}
	first <- engine.StreamEvent{Type: "done"}
	close(first)

	out := srv.streamWithQueuedTurns(context.Background(), "legacy-cap-1", sess, first)
	var contents []string
	timeout := time.After(15 * time.Second)
loop:
	for {
		select {
		case ev, ok := <-out:
			if !ok {
				break loop
			}
			if ev.Type == "notice" {
				t.Fatalf("legacy mode emitted a drop notice: %+v", ev)
			}
			if ev.Type == "content" {
				contents = append(contents, ev.Content)
			}
		case <-timeout:
			t.Fatal("merged stream did not close in legacy mode")
		}
	}
	if len(contents) != 1 || contents[0] != "echo:first turn" {
		t.Fatalf("legacy contents = %v, want only the primary turn (no queued delivery, no notice)", contents)
	}
}
