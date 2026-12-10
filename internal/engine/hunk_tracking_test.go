package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestHunkTrackingWiring covers the ToolService surface behind
// Session.EnableHunkTracking/HunkTracker/SetShipAutoCommit: enabling is
// idempotent, BeginTurn runs against the working directory, and the
// auto-ship opt-in defaults off.
func TestHunkTrackingWiring(t *testing.T) {
	s := &ToolService{workingDir: t.TempDir()}
	if s.HunkTracker() != nil {
		t.Fatal("tracker must be nil before EnableHunkTracking")
	}
	if s.ShipAutoCommit() {
		t.Fatal("auto-ship must default off")
	}
	s.EnableHunkTracking()
	s.EnableHunkTracking() // idempotent
	tr := s.HunkTracker()
	if tr == nil {
		t.Fatal("tracker missing after EnableHunkTracking")
	}
	defer func() { _ = os.RemoveAll(tr.ShadowRoot()) }()
	// Non-repo temp dir: BeginTurn must not panic (soft failure by design).
	s.beginHunkTurn(context.Background())
	if tr.Turn() != 1 {
		t.Fatalf("turn = %d, want 1 after beginHunkTurn", tr.Turn())
	}
	// Tool-layer hook surface: recording a path outside the root is a no-op.
	tr.BeforeMutate(filepath.Join(t.TempDir(), "elsewhere.txt"))
	tr.AfterMutate(filepath.Join(t.TempDir(), "elsewhere.txt"))
	if len(tr.AgentFiles()) != 0 {
		t.Fatalf("outside-root path must not attribute: %v", tr.AgentFiles())
	}
	// maybeAutoShip is a no-op when opted out, and when opted in with no
	// agent files.
	s.maybeAutoShip(context.Background())
	s.SetShipAutoCommit(true)
	if !s.ShipAutoCommit() {
		t.Fatal("auto-ship not enabled")
	}
	s.maybeAutoShip(context.Background()) // no agent files: must not error/panic
}
