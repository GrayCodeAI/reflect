package hunkreview

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %s (%v)", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	gitRun(t, dir, "init")
	gitRun(t, dir, "config", "user.email", "test@test.com")
	gitRun(t, dir, "config", "user.name", "Test")
	return dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newTracker(t *testing.T, root string) *Tracker {
	t.Helper()
	return NewTrackerWithShadow(root, "test-session", filepath.Join(t.TempDir(), "shadow"))
}

// TestRejectHunkPreservesUserEdit is the core P1-4 requirement: in one file,
// the user edits line A before the turn and the agent edits line B during
// the turn. Rejecting the agent hunk must restore line B and keep line A.
func TestRejectHunkPreservesUserEdit(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "code.txt")
	writeFile(t, f, "line A original\nline B original\nline C\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	// User edits line A before the turn (pre-existing dirty change).
	writeFile(t, f, "line A USER\nline B original\nline C\n")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	if got := tr.PreDirtyFiles(); len(got) != 1 || got[0] != "code.txt" {
		t.Fatalf("pre-dirty = %v, want [code.txt]", got)
	}

	// Agent edits line B via the tool-layer hooks.
	tr.BeforeMutate(f)
	writeFile(t, f, "line A USER\nline B AGENT\nline C\n")
	tr.AfterMutate(f)

	hunks, err := tr.Hunks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hunks) != 1 {
		t.Fatalf("agent hunks = %d (%+v), want exactly 1 (line B only)", len(hunks), hunks)
	}
	if hunks[0].File != "code.txt" || hunks[0].Added != 1 || hunks[0].Removed != 1 {
		t.Fatalf("unexpected hunk: %+v", hunks[0])
	}
	if !strings.Contains(hunks[0].Patch, "line B AGENT") || strings.Contains(hunks[0].Patch, "line A USER") && strings.Contains(hunks[0].Patch, "-line A") {
		t.Fatalf("agent hunk must not contain the user's line A edit as a removal: %q", hunks[0].Patch)
	}

	if err := tr.RejectHunk(ctx, hunks[0].ID); err != nil {
		t.Fatalf("RejectHunk: %v", err)
	}
	data, _ := os.ReadFile(f)
	want := "line A USER\nline B original\nline C\n"
	if string(data) != want {
		t.Fatalf("after reject:\n got %q\nwant %q (user edit intact, agent edit undone)", data, want)
	}
	// The rejected hunk no longer appears in the agent patch set.
	after, err := tr.Hunks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 0 {
		t.Fatalf("after reject, agent hunks = %d, want 0", len(after))
	}
}

func TestShadowRestoreBaseline(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "a.txt")
	writeFile(t, f, "original\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	// Agent edits existing file and creates a new one.
	tr.BeforeMutate(f)
	writeFile(t, f, "agent edit\n")
	tr.AfterMutate(f)
	newF := filepath.Join(root, "new.txt")
	tr.BeforeMutate(newF)
	writeFile(t, newF, "created by agent\n")
	tr.AfterMutate(newF)

	// Shadow copies live under user state, never in the repo tree.
	manifest := tr.Manifest()
	if !strings.Contains(manifest.Root, "") || strings.HasPrefix(tr.ShadowRoot(), root) {
		t.Fatalf("shadow root %q must not be inside repo %q", tr.ShadowRoot(), root)
	}
	if _, err := os.Stat(tr.afterPath("a.txt")); err != nil {
		t.Fatalf("after/ shadow copy missing: %v", err)
	}

	if err := tr.RestoreBaseline(ctx); err != nil {
		t.Fatalf("RestoreBaseline: %v", err)
	}
	data, _ := os.ReadFile(f)
	if string(data) != "original\n" {
		t.Fatalf("restored a.txt = %q, want original", data)
	}
	if _, err := os.Stat(newF); !os.IsNotExist(err) {
		t.Fatalf("agent-created file should be removed by restore, stat err=%v", err)
	}
}

func TestShadowSkipsLargeFilesAndSymlinks(t *testing.T) {
	root := newRepo(t)
	big := filepath.Join(root, "big.txt")
	writeFile(t, big, strings.Repeat("x", 5000)+"\n")
	link := filepath.Join(root, "link.txt")
	target := filepath.Join(root, "big.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	tr.SetCaps(1024, 4096) // tiny caps: big.txt must be skipped, budget must trip
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(big)
	tr.BeforeMutate(link)

	skipped := tr.Skipped()
	byPath := map[string]string{}
	for _, s := range skipped {
		byPath[s.Path] = s.Reason
	}
	if reason, ok := byPath["big.txt"]; !ok || !strings.Contains(reason, "too large") {
		t.Fatalf("big.txt skip = %q (present=%v), want too-large guard; all=%v", reason, ok, skipped)
	}
	if reason, ok := byPath["link.txt"]; !ok || !strings.Contains(reason, "symlink") {
		t.Fatalf("link.txt skip = %q (present=%v), want symlink guard; all=%v", reason, ok, skipped)
	}
	if _, err := os.Lstat(tr.baselinePath("big.txt")); err == nil {
		t.Fatal("oversize file must not be copied into shadow baseline")
	}
	if !strings.Contains(BlindSpotNotice, "symlinks are skipped") || !strings.Contains(BlindSpotNotice, "shell side effects are irreversible") {
		t.Fatalf("blind-spot copy incomplete: %q", BlindSpotNotice)
	}
}

func TestRecordToolResultAttribution(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "svc.txt")
	writeFile(t, f, "v1\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	// Simulate an Edit tool result arriving through the post-tool hook.
	writeFile(t, f, "v2 agent\n")
	tr.RecordToolResult(ctx, "Edit", map[string]any{"path": f}, false)
	// Read/Bash results must not attribute files.
	tr.RecordToolResult(ctx, "Read", map[string]any{"path": f}, false)
	tr.RecordToolResult(ctx, "Bash", map[string]any{"command": "echo hi"}, false)
	// Failed edits must not attribute.
	tr.RecordToolResult(ctx, "Edit", map[string]any{"path": filepath.Join(root, "ghost.txt")}, true)

	if got := tr.AgentFiles(); len(got) != 1 || got[0] != "svc.txt" {
		t.Fatalf("agent files = %v, want [svc.txt]", got)
	}
	hunks, err := tr.Hunks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hunks) != 1 || !strings.Contains(hunks[0].Patch, "+v2 agent") {
		t.Fatalf("hunks = %+v, want one v2 hunk", hunks)
	}
}

// TestRecordToolResultPatchSmartCreateFallback pins the MutatingTools
// entries added with the guarded-write routing: SmartCreate results
// attribute through the post-tool fallback (idempotent when the hooks
// already captured), while Patch results attribute nothing here because
// PathFromArgs cannot extract paths from Patch's multi-file patch
// argument — Patch baselines come from the tool-layer hooks instead.
func TestRecordToolResultPatchSmartCreateFallback(t *testing.T) {
	if !MutatingTools["patch"] || !MutatingTools["smartcreate"] {
		t.Fatalf("MutatingTools must list patch/smartcreate, got %v", MutatingTools)
	}
	root := newRepo(t)
	f := filepath.Join(root, "svc.txt")
	writeFile(t, f, "v1\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, f, "v2 agent\n")
	tr.RecordToolResult(ctx, "SmartCreate", map[string]any{"path": f}, false)
	if got := tr.AgentFiles(); len(got) != 1 || got[0] != "svc.txt" {
		t.Fatalf("agent files = %v, want [svc.txt] via SmartCreate fallback", got)
	}
	// Patch's only arg is the patch body: no path to extract, so the
	// fallback must not attribute anything (hooks do that job).
	tr.RecordToolResult(ctx, "Patch", map[string]any{"patch": "*** Begin Patch\n*** Update File: svc.txt\n*** End Patch"}, false)
	if got := tr.AgentFiles(); len(got) != 1 || got[0] != "svc.txt" {
		t.Fatalf("agent files = %v, want unchanged [svc.txt]", got)
	}
}

func TestParseDiff(t *testing.T) {
	diff := "diff --git a/x.go b/x.go\n" +
		"index 111..222 100644\n" +
		"--- a/x.go\n" +
		"+++ b/x.go\n" +
		"@@ -1,2 +1,3 @@ func main\n" +
		" a\n" +
		"+b\n" +
		" c\n" +
		"@@ -10 +10 @@\n" +
		"-old\n" +
		"+new\n" +
		"diff --git a/y.go b/y.go\n" +
		"--- a/y.go\n" +
		"+++ b/y.go\n" +
		"@@ -1 +1 @@\n" +
		"-x\n" +
		"+y\n"
	hunks := ParseDiff(diff)
	if len(hunks) != 3 {
		t.Fatalf("hunks = %d, want 3", len(hunks))
	}
	if hunks[0].File != "x.go" || hunks[0].Added != 1 || hunks[0].Removed != 0 || hunks[0].OldStart != 1 || hunks[0].NewLines != 3 {
		t.Fatalf("hunk0 = %+v", hunks[0])
	}
	if hunks[2].File != "y.go" || hunks[2].Removed != 1 {
		t.Fatalf("hunk2 = %+v", hunks[2])
	}
	for _, h := range hunks {
		if h.ID == "" || !strings.HasPrefix(h.Patch, "diff --git ") {
			t.Fatalf("hunk missing id/patch header: %+v", h)
		}
	}
}

func TestRejectHunkConflictKeepsBoth(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "c.txt")
	// Enough lines that agent and user edits form separate hunks only when
	// far apart; here the user later edits the SAME line the agent changed,
	// which must conflict rather than silently clobber.
	writeFile(t, f, "one\ntwo\nthree\n")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)
	writeFile(t, f, "one\ntwo AGENT\nthree\n")
	tr.AfterMutate(f)
	hunks, err := tr.Hunks(ctx)
	if err != nil || len(hunks) != 1 {
		t.Fatalf("hunks=%v err=%v", hunks, err)
	}
	// User now edits the agent's line.
	writeFile(t, f, "one\ntwo USER-OVERWRITE\nthree\n")
	if err := tr.RejectHunk(ctx, hunks[0].ID); err == nil {
		t.Fatal("expected conflict error when the agent line was overwritten")
	}
	data, _ := os.ReadFile(f)
	if string(data) != "one\ntwo USER-OVERWRITE\nthree\n" {
		t.Fatalf("conflict must keep user version intact, got %q", data)
	}
}

// A removed SQL or Lua comment "-- x" is the diff line "--- x", which looks
// like the header with the file name.
func TestRejectHunkRestoresLinesThatLookLikeHeaders(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "db", "my schema.sql")
	before := "-- users of the shop\ncreate table users (id int);\n++ counter\n"
	writeFile(t, f, before)
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)
	writeFile(t, f, "create table users (id int);\n")
	tr.AfterMutate(f)

	hunks, err := tr.Hunks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hunks) != 1 || hunks[0].File != "db/my schema.sql" || hunks[0].Removed != 2 {
		t.Errorf("hunks = %+v, want one of db/my schema.sql with two removed lines", hunks)
	}
	if err := tr.RejectHunk(ctx, hunks[0].ID); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(f); err != nil || string(got) != before {
		t.Fatalf("after the undo (%v):\n%s\nwant:\n%s", err, got, before)
	}
}

func TestRestoreBaselineKeepsTheFileMode(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "run.sh")
	writeFile(t, f, "#!/bin/sh\necho one\n")
	if err := os.Chmod(f, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-m", "initial")

	tr := newTracker(t, root)
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)
	writeFile(t, f, "#!/bin/sh\necho two\n")
	tr.AfterMutate(f)
	if err := tr.RestoreBaseline(ctx); err != nil {
		t.Fatal(err)
	}
	if status := gitRun(t, root, "status", "--porcelain"); status != "" {
		t.Fatalf("the file is not as it was: %s\n%s", status, gitRun(t, root, "diff"))
	}
}
