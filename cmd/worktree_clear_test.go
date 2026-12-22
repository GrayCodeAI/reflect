package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Clearing worktrees must not throw away work that exists nowhere else.
func TestWorktreeClearKeepsUnsavedWork(t *testing.T) {
	repo := t.TempDir()
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, repo, "init", "-b", "main")
	runGitTestCmd(t, repo, "config", "user.email", "test@example.com")
	runGitTestCmd(t, repo, "config", "user.name", "Reflect Test")
	runGitTestCmd(t, repo, "commit", "--allow-empty", "-m", "init")
	managed := filepath.Join(repo, ".reflect", "worktrees")
	mine := filepath.Join(t.TempDir(), "mine")
	for branch, dir := range map[string]string{
		"agent-done": filepath.Join(managed, "done"), "agent-dirty": filepath.Join(managed, "dirty"),
		"agent-ahead": filepath.Join(managed, "ahead"), "my-feature": mine,
	} {
		runGitTestCmd(t, repo, "worktree", "add", "-b", branch, dir)
	}
	unsaved := filepath.Join(managed, "dirty", "unsaved.txt")
	if err := os.WriteFile(unsaved, []byte("not committed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, filepath.Join(managed, "ahead"), "commit", "--allow-empty", "-m", "agent work")
	runGitTestCmd(t, mine, "commit", "--allow-empty", "-m", "my work")

	oldCwd, oldAll := worktreeCwd, worktreeAll
	t.Cleanup(func() { worktreeCwd, worktreeAll = oldCwd, oldAll })
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	worktreeCwd, worktreeAll = sub, true
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := runWorktree(cmd, []string{"clear"}); err == nil {
		t.Errorf("worktrees were kept, but clear reports success:\n%s", out.String())
	}

	if _, err := os.Stat(unsaved); err != nil {
		t.Errorf("uncommitted work was deleted: %v\n%s", err, out.String())
	}
	branches := runGitTestCmd(t, repo, "branch", "--format=%(refname:short)")
	for _, want := range []string{"agent-dirty", "agent-ahead", "my-feature"} {
		if !strings.Contains(branches, want) {
			t.Errorf("branch %s was deleted with its commits\n%s", want, out.String())
		}
	}
	if _, err := os.Stat(filepath.Join(managed, "done")); !os.IsNotExist(err) {
		t.Errorf("finished worktree was not cleared: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "main working tree") {
		t.Errorf("clear tried to remove the repository itself:\n%s", out.String())
	}
}

// "add -B" said nothing when git refused to move the branch, and checked out
// its old commit.
func TestWorktreeAddReportsABranchThatWasNotReset(t *testing.T) {
	repo := t.TempDir()
	runGitTestCmd(t, repo, "init", "-b", "main")
	runGitTestCmd(t, repo, "config", "user.email", "test@example.com")
	runGitTestCmd(t, repo, "config", "user.name", "Reflect Test")
	runGitTestCmd(t, repo, "commit", "--allow-empty", "-m", "init")
	runGitTestCmd(t, repo, "branch", "topic")

	oldCwd, oldForce := worktreeCwd, worktreeForce
	t.Cleanup(func() { worktreeCwd, worktreeForce = oldCwd, oldForce })
	worktreeCwd, worktreeForce = repo, "topic"
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	if err := runWorktree(cmd, []string{"add", filepath.Join(t.TempDir(), "wt"), "no-such-commit"}); err == nil {
		t.Fatalf("the branch was not reset, but add reports success:\n%s", out.String())
	}
}
