package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	reflectsession "github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/testutil"
)

// The lease lives in the session record, which a running turn rewrites when it
// ends. Neither may undo the other: a granted lease must hold, and the turn's
// answer must be saved.
func TestLeaseDuringRunKeepsLeaseAndTurn(t *testing.T) {
	for _, backend := range []string{"jsonl", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			t.Setenv("REFLECT_SESSION_BACKEND", backend)
			const id = "lease-run"
			seedDaemonSession(t, id)
			client := &echoClient{release: make(chan struct{}), started: make(chan struct{})}
			srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, followUpTestFactory(client, make(chan *engine.Session, 1)))
			addr := startTestDaemon(t, srv)
			defer srv.Stop(context.Background())
			release := guardEchoRelease(client)
			defer release()
			acquire := func() (int, string) {
				resp := httpDo(t, http.MethodPost, "http://"+addr+"/v1/sessions/"+id+"/lease")
				defer resp.Body.Close()
				var body map[string]string
				_ = json.NewDecoder(resp.Body).Decode(&body)
				return resp.StatusCode, body["fence"]
			}

			done := postChatAsync(addr, ChatRequest{Prompt: "important work", SessionID: id})
			waitGenerationStarted(t, client, done)
			status, fence := acquire()
			release()
			if outcome := awaitChat(t, done); outcome.status != http.StatusOK {
				t.Errorf("the lease made the running turn fail: status=%d body=%s", outcome.status, outcome.body)
			}
			saved, err := reflectsession.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(saved.Messages); n == 0 || !strings.Contains(saved.Messages[n-1].Content, "echo:important work") {
				t.Errorf("the turn's answer was not saved: %+v", saved.Messages)
			}
			if status == http.StatusOK && saved.Fence != fence {
				t.Errorf("lease %q was granted, but the running turn dropped it (stored %q)", fence, saved.Fence)
			}
			if status != http.StatusOK && status != http.StatusConflict {
				t.Errorf("lease during a run = %d", status)
			}

			// After the turn the lease works.
			if status, fence := acquire(); status != http.StatusOK || fence == "" || reflectsession.FenceOf(id) != fence {
				t.Fatalf("lease after the run = %d, fence %q, stored %q", status, fence, reflectsession.FenceOf(id))
			}
		})
	}
}
