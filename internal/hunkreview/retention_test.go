package hunkreview

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Per-turn wipe: BeginTurn #2 deletes turn-1 (this tracker, this process,
// manifest-verified), leaves the current turn intact, and never touches
// files outside the shadow root.
func TestBeginTurnWipesPriorTurnDirs(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "a.txt")
	writeFile(t, f, "one\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	shadowParent := t.TempDir()
	shadowRoot := filepath.Join(shadowParent, "shadow", "test-session")
	tr := NewTrackerWithShadow(root, "test-session", shadowRoot)
	sentinel := filepath.Join(shadowParent, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("user file"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)
	writeFile(t, f, "one agent\n")
	tr.AfterMutate(f)
	turn1Baseline := filepath.Join(shadowRoot, "turn-1", "baseline", "a.txt")
	if data, err := os.ReadFile(turn1Baseline); err != nil || string(data) != "one\n" {
		t.Fatalf("turn-1 baseline = %q err=%v, want pre-agent content", data, err)
	}

	writeFile(t, f, "two\n")
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(shadowRoot, "turn-1")); !os.IsNotExist(err) {
		t.Fatalf("turn-1 dir must be wiped at BeginTurn #2 (stat err=%v)", err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "user file" {
		t.Fatalf("outside-root sentinel = %q err=%v, want untouched", data, err)
	}

	// Turn-2 capture lands in the new turn dir and stays intact.
	tr.BeforeMutate(f)
	turn2Baseline := filepath.Join(shadowRoot, "turn-2", "baseline", "a.txt")
	if data, err := os.ReadFile(turn2Baseline); err != nil || string(data) != "two\n" {
		t.Fatalf("turn-2 baseline = %q err=%v, want current-turn content", data, err)
	}
	if _, err := os.Lstat(filepath.Join(shadowRoot, "turn-1")); !os.IsNotExist(err) {
		t.Fatalf("turn-1 must stay gone (stat err=%v)", err)
	}
}

// A turn dir whose manifest names a different session is foreign: the
// per-turn wipe must skip it rather than delete by name alone.
func TestBeginTurnWipeSkipsForeignManifest(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "a.txt")
	writeFile(t, f, "one\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	shadowRoot := filepath.Join(t.TempDir(), "shadow", "test-session")
	tr := NewTrackerWithShadow(root, "test-session", shadowRoot)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)

	foreign := filepath.Join(shadowRoot, "turn-1", "manifest.json")
	if err := os.WriteFile(foreign, []byte(`{"session_id":"other-session","turn":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(shadowRoot, "turn-1", "baseline", "a.txt")); err != nil {
		t.Fatalf("foreign turn dir must survive BeginTurn wipe: %v", err)
	}
}

// A fresh tracker for the same session (reattach in a new process) must
// not wipe dirs a previous tracker instance created: its counter starts
// at 0, so no prior turn is a candidate this process.
func TestBeginTurnDoesNotWipePreviousTrackerDirs(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "a.txt")
	writeFile(t, f, "one\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	shadowRoot := filepath.Join(t.TempDir(), "shadow", "test-session")
	ctx := context.Background()
	first := NewTrackerWithShadow(root, "test-session", shadowRoot)
	if err := first.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	first.BeforeMutate(f)
	first.AfterMutate(f)
	marker := filepath.Join(shadowRoot, "turn-1", "after", "a.txt")
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("setup: turn-1 after snapshot missing: %v", err)
	}

	second := NewTrackerWithShadow(root, "test-session", shadowRoot)
	if err := second.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("reattached tracker must not wipe previous tracker dirs: %v", err)
	}
}

// Close removes an owned ephemeral session root, and is terminal: hooks
// and BeginTurn afterwards recreate nothing.
func TestTrackerCloseRemovesOwnedRootAndIsTerminal(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "a.txt")
	writeFile(t, f, "one\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	shadowRoot := filepath.Join(t.TempDir(), "shadow", "session-123456789")
	tr := NewTrackerWithShadow(root, "session-123456789", shadowRoot)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)
	tr.AfterMutate(f)

	if err := tr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Lstat(shadowRoot); !os.IsNotExist(err) {
		t.Fatalf("shadow root must be removed (stat err=%v)", err)
	}

	tr.BeforeMutate(f)
	tr.AfterMutate(f)
	tr.RecordToolResult(ctx, "Write", map[string]any{"path": f}, false)
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(shadowRoot); !os.IsNotExist(err) {
		t.Fatalf("hooks after Close must not recreate the shadow root (stat err=%v)", err)
	}
}

// Close aborts the whole removal when any entry is unverifiable; nothing
// is deleted on refusal.
func TestTrackerCloseAbortsOnForeignEntry(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "a.txt")
	writeFile(t, f, "one\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	shadowRoot := filepath.Join(t.TempDir(), "shadow", "session-123456789")
	tr := NewTrackerWithShadow(root, "session-123456789", shadowRoot)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)
	if err := os.WriteFile(filepath.Join(shadowRoot, "user-note.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := tr.Close(); err == nil {
		t.Fatal("Close must refuse when an entry is unverifiable")
	}
	if _, err := os.Lstat(filepath.Join(shadowRoot, "turn-1", "baseline", "a.txt")); err != nil {
		t.Fatalf("aborted Close must delete nothing: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(shadowRoot, "user-note.txt")); err != nil {
		t.Fatalf("foreign entry must survive aborted Close: %v", err)
	}
}
