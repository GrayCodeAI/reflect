package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/hunkreview"
	"github.com/GrayCodeAI/reflect/internal/testutil"
)

// hunkTrackerFactory builds sessions carrying an explicit hunk tracker so
// the daemon's per-request shadow cleanup can be exercised end to end.
func hunkTrackerFactory(root, sessionID, shadowRoot string, captured **hunkreview.Tracker) SessionFactory {
	return func(req ChatRequest) (*engine.Session, error) {
		sess := engine.NewSessionWithClient(
			engine.NewMockClientForTest(),
			"test-provider",
			"test-model",
			"test system prompt",
			nil,
			false,
		)
		if err := sess.SetMaxTurns(1); err != nil {
			return nil, err
		}
		tr := hunkreview.NewTrackerWithShadow(root, sessionID, shadowRoot)
		if captured != nil {
			*captured = tr
		}
		sess.SetHunkTracker(tr)
		return sess, nil
	}
}

func waitForPathGone(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("path %s still exists after request cleanup", path)
}

// The daemon mints an ephemeral session-<nano> tracker per request; its
// shadow dir is dead at request end and must be removed, not orphaned.
func TestDaemonChatCleansEphemeralHunkShadow(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	repoRoot := t.TempDir()
	shadowRoot := filepath.Join(t.TempDir(), "shadow", "session-1234567890123")

	var captured *hunkreview.Tracker
	srv := New(Config{Port: 0, Host: testutil.LoopbackHost},
		hunkTrackerFactory(repoRoot, "session-1234567890123", shadowRoot, &captured))
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	resp, _ := postDaemonChat(t, addr, ChatRequest{Prompt: "hi"}, "")
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("chat status = %d, want 200", resp.StatusCode)
	}
	if captured == nil || captured.Turn() != 1 {
		t.Fatalf("setup: tracker turn = %v, want a begun turn that created the shadow", captured)
	}
	waitForPathGone(t, shadowRoot)
}

// A named-session tracker is never auto-deleted by the daemon: its shadow
// may be reattachable by a later session with the same ID.
func TestDaemonChatKeepsNamedHunkShadow(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	repoRoot := t.TempDir()
	shadowRoot := filepath.Join(t.TempDir(), "shadow", "named-session")

	srv := New(Config{Port: 0, Host: testutil.LoopbackHost},
		hunkTrackerFactory(repoRoot, "named-session", shadowRoot, nil))
	addr := startTestDaemon(t, srv)
	defer srv.Stop(context.Background())

	resp, _ := postDaemonChat(t, addr, ChatRequest{Prompt: "hi"}, "")
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("chat status = %d, want 200", resp.StatusCode)
	}
	// Handler defers run on return; give any (incorrect) cleanup a window
	// to act, then assert the named shadow survived with its manifest.
	time.Sleep(250 * time.Millisecond)
	if _, err := os.Lstat(filepath.Join(shadowRoot, "turn-1", "manifest.json")); err != nil {
		t.Fatalf("named-session shadow must be retained: %v", err)
	}
}
