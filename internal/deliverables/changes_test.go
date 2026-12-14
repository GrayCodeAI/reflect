package deliverables

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTracker_GitWorkingTreeSnapshotDoesNotDirtyIndex(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Tester")

	mainGo := filepath.Join(dir, "main.go")
	_ = os.WriteFile(mainGo, []byte("package main\nfunc main() {}\n"), 0o644)
	run("add", "main.go")
	run("commit", "-m", "init")

	tr := NewTracker()
	defer tr.Close()

	tr.BeginTurn(context.Background(), 1, dir)
	// Edit existing tracked file and add a new untracked file during the turn.
	_ = os.WriteFile(mainGo, []byte("package main\nfunc main() { println(1) }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("new\n"), 0o644)

	sum := tr.EndTurn(context.Background(), 1)
	if sum.TotalFiles != 2 {
		t.Fatalf("TotalFiles = %d, want 2: %+v", sum.TotalFiles, sum)
	}
	d, ok := tr.Diff(1, "extra.txt")
	if !ok || d.Status != StatusAdded || !strings.Contains(d.Patch, "+new") {
		t.Fatalf("expected added extra.txt diff, got ok=%v diff=%+v", ok, d)
	}

	// Verify real repo index was NOT modified (extra.txt stays untracked).
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = dir
	statusBytes, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(statusBytes), "?? extra.txt") {
		t.Fatalf("real git index mutated by snapshot: %q", string(statusBytes))
	}
}

func TestTracker_NonGitFallbackCaptures(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "notes.txt")
	_ = os.WriteFile(target, []byte("line 1\nline 2\n"), 0o644)

	tr := NewTracker()
	defer tr.Close()

	tr.BeginTurn(context.Background(), 2, dir)
	tr.BeforeMutate(target)
	_ = os.WriteFile(target, []byte("line 1\nline 2 updated\nline 3\n"), 0o644)
	tr.AfterMutate(target)

	sum := tr.EndTurn(context.Background(), 2)
	if sum.TotalFiles != 1 || sum.Files[0].Status != StatusModified || sum.Files[0].Added != 2 || sum.Files[0].Removed != 1 {
		t.Fatalf("unexpected fallback summary: %+v", sum)
	}
}
