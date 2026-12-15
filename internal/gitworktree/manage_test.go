package gitworktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runManageGit(t, repo, "init", "-b", "main")
	runManageGit(t, repo, "config", "user.name", "Test")
	runManageGit(t, repo, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("line1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runManageGit(t, repo, "add", "shared.txt")
	runManageGit(t, repo, "commit", "-m", "init")
	return repo
}

func runManageGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(
		os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestInspectDiffMergeAndDropWorktree(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)

	wtPath, branch, _, err := CreateWithBranch(ctx, repo, "feat/child-a")
	if err != nil {
		t.Fatalf("CreateWithBranch: %v", err)
	}

	// Commit one change inside child worktree + add a dirty file temporarily.
	if err := os.WriteFile(filepath.Join(wtPath, "char_a.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runManageGit(t, wtPath, "add", "char_a.go")
	runManageGit(t, wtPath, "commit", "-m", "add char A")

	info, err := Inspect(ctx, repo, wtPath, "main")
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if !info.Exists || info.Branch != "feat/child-a" || info.CommitsAhead != 1 || info.HasConflicts {
		t.Fatalf("unexpected WorktreeInfo: %+v", info)
	}

	diffOut, err := Diff(ctx, repo, wtPath, "main")
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diffOut, "char_a.go") {
		t.Fatalf("expected char_a.go in diff:\n%s", diffOut)
	}

	// Unforced drop should refuse because commit is unmerged.
	if err := RemoveWorktreeAndBranch(ctx, repo, wtPath, branch, false); err == nil {
		t.Fatal("expected unforced drop of unmerged branch to fail")
	}

	// Merge into main cleanly.
	if _, err := Merge(ctx, repo, wtPath, branch, "squash"); err != nil {
		t.Fatalf("Merge failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "char_a.go")); err != nil {
		t.Fatalf("expected merged file in main repo: %v", err)
	}

	// Force drop removes worktree directory and branch.
	if err := RemoveWorktreeAndBranch(ctx, repo, wtPath, branch, true); err != nil {
		t.Fatalf("RemoveWorktreeAndBranch: %v", err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree dir deleted, stat err=%v", err)
	}
}
