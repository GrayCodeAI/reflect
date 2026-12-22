package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/testutil"
)

// http.Server.WriteTimeout is absolute and starts with the request. A buffered
// JSON run that takes longer must still deliver its answer.
func TestDaemon_JSONAnswerSurvivesServerWriteTimeout(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	seedDaemonSession(t, "long-run")
	client := &echoClient{release: make(chan struct{}), started: make(chan struct{})}
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost}, followUpTestFactory(client, make(chan *engine.Session, 1)))
	srv.server.WriteTimeout = 200 * time.Millisecond
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())
	release := guardEchoRelease(client)
	defer release()

	start := time.Now()
	done := postChatAsync(addr, ChatRequest{Prompt: "slow task", SessionID: "long-run"})
	waitGenerationStarted(t, client, done)
	time.Sleep(time.Until(start.Add(2 * srv.server.WriteTimeout)))
	release()

	outcome := awaitChat(t, done)
	if outcome.status != http.StatusOK || outcome.chat.Response != "echo:slow task" {
		t.Fatalf("status=%d response=%q body=%q", outcome.status, outcome.chat.Response, outcome.body)
	}
}
