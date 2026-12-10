package hunkreview

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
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

// seedShadowSession creates parent/<name>/turn-1/manifest.json naming
// manifestSession, then backdates the turn dir and session dir mtimes.
// manifestCreated is written into the manifest verbatim (RFC3339); pass
// zero to leave the field out entirely.
func seedShadowSession(t *testing.T, parent, name, manifestSession string, dirAge, turnAge time.Duration, now time.Time, manifestCreated time.Time) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	turn := filepath.Join(dir, "turn-1")
	if err := os.MkdirAll(turn, 0o750); err != nil {
		t.Fatal(err)
	}
	created := ""
	if !manifestCreated.IsZero() {
		created = fmt.Sprintf(`,"created_at":%q`, manifestCreated.Format(time.RFC3339))
	}
	manifest := fmt.Sprintf(`{"session_id":%q,"turn":1%s}`, manifestSession, created)
	if err := os.WriteFile(filepath.Join(turn, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(turn, now.Add(-turnAge), now.Add(-turnAge)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, now.Add(-dirAge), now.Add(-dirAge)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Cross-session prune: only a stale, verified-owned, canonically-named
// ephemeral dir is removed. Fresh, current-session, foreign (manifest
// mismatch / foreign entry / missing manifest), non-canonical-name,
// named-session, symlinked, and empty dirs all survive — doubt means keep.
func TestPruneStaleShadowSiblings(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "shadow")
	if err := os.MkdirAll(parent, 0o750); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	stale := 8 * 24 * time.Hour
	fresh := time.Hour
	oldCreated := now.Add(-stale)

	removed := seedShadowSession(t, parent, "session-111111111", "session-111111111", stale, stale, now, oldCreated)
	kept := map[string]string{}
	kept["fresh"] = seedShadowSession(t, parent, "session-222222222", "session-222222222", fresh, fresh, now, now.Add(-fresh))
	kept["current"] = seedShadowSession(t, parent, "session-333333333", "session-333333333", stale, stale, now, oldCreated)
	kept["foreign-manifest"] = seedShadowSession(t, parent, "session-444444444", "someone-else", stale, stale, now, oldCreated)
	kept["named-session"] = seedShadowSession(t, parent, "test-session", "test-session", stale, stale, now, oldCreated)
	kept["leading-zero"] = seedShadowSession(t, parent, "session-0123", "session-0123", stale, stale, now, oldCreated)
	kept["fresh-manifest-created"] = seedShadowSession(t, parent, "session-888888888", "session-888888888", stale, stale, now, now.Add(-fresh))
	kept["fresh-turn-dir"] = seedShadowSession(t, parent, "session-999999999", "session-999999999", stale, fresh, now, oldCreated)

	// Foreign entry inside an otherwise-owned stale dir.
	foreignEntry := seedShadowSession(t, parent, "session-555555555", "session-555555555", stale, stale, now, oldCreated)
	if err := os.WriteFile(filepath.Join(foreignEntry, "user-note.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(foreignEntry, now.Add(-stale), now.Add(-stale)); err != nil {
		t.Fatal(err)
	}
	kept["foreign-entry"] = foreignEntry

	// Missing manifest: doubt means keep (stricter than Close).
	missingManifest := filepath.Join(parent, "session-777777777", "turn-1")
	if err := os.MkdirAll(missingManifest, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(missingManifest, now.Add(-stale), now.Add(-stale)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(parent, "session-777777777"), now.Add(-stale), now.Add(-stale)); err != nil {
		t.Fatal(err)
	}
	kept["missing-manifest"] = filepath.Join(parent, "session-777777777")

	// Symlinked session dir pointing at a stale verified dir elsewhere.
	linkTarget := seedShadowSession(t, t.TempDir(), "session-666666666", "session-666666666", stale, stale, now, oldCreated)
	link := filepath.Join(parent, "session-666666666")
	if err := os.Symlink(linkTarget, link); err != nil {
		t.Fatal(err)
	}
	kept["symlink"] = link

	if got := pruneStaleShadowSiblings(parent, "session-333333333", now, DefaultShadowRetention); got != 1 {
		t.Fatalf("pruned %d dirs, want exactly 1 (the stale owned one)", got)
	}
	if _, err := os.Lstat(removed); !os.IsNotExist(err) {
		t.Fatalf("stale owned dir must be removed (stat err=%v)", err)
	}
	for label, dir := range kept {
		if _, err := os.Lstat(dir); err != nil {
			t.Fatalf("%s dir must survive prune: %v", label, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(linkTarget, "turn-1", "manifest.json")); err != nil {
		t.Fatalf("symlink target must be untouched: %v", err)
	}
	// A non-positive retention disables pruning entirely.
	if got := pruneStaleShadowSiblings(parent, "session-333333333", now, 0); got != 0 {
		t.Fatalf("zero retention pruned %d dirs, want 0", got)
	}
	// Missing parent is a no-op, not an error.
	if got := pruneStaleShadowSiblings(filepath.Join(parent, "nope"), "x", now, DefaultShadowRetention); got != 0 {
		t.Fatalf("missing parent pruned %d dirs, want 0", got)
	}
}
