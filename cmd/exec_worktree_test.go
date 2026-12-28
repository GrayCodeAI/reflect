package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExecWorktreeCleansEmptyDirectoryAfterFailedAdd(t *testing.T) {
	repo := t.TempDir()
	tmp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, tmp)
	}
	runGitTestCmd(t, repo, "init", "-b", "main")
	if _, err := createExecWorktree(repo, "missing", "reflect-exec/test"); err == nil {
		t.Fatal("a nonexistent base was accepted")
	}
	if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
		t.Fatalf("leftover temporary files: %v, %v", entries, err)
	}
}

// The folder of an isolated run is the only place its edits exist until
// somebody commits them.
func TestExecWorktreeKeepsUncommittedWork(t *testing.T) {
	for _, tc := range []struct {
		name  string
		dirty bool
	}{
		{"uncommitted edit", true},
		{"nothing left behind", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			t.Setenv("TMPDIR", t.TempDir())
			runGitTestCmd(t, repo, "init", "-b", "main")
			runGitTestCmd(t, repo, "config", "commit.gpgsign", "false")
			runGitTestCmd(t, repo, "config", "user.email", "test@example.com")
			runGitTestCmd(t, repo, "config", "user.name", "Reflect Test")
			runGitTestCmd(t, repo, "commit", "--allow-empty", "-m", "init")

			wt, err := createExecWorktree(repo, "main", "reflect-exec/test")
			if err != nil {
				t.Fatal(err)
			}
			edit := filepath.Join(wt, "limiter.go")
			if tc.dirty {
				if err := os.WriteFile(edit, []byte("package limiter\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cleanupExecWorktree(repo, wt, "reflect-exec/test")
			if _, err := os.Stat(edit); tc.dirty && err != nil {
				t.Fatalf("the run's edit was deleted with its worktree: %v", err)
			}
			if _, err := os.Stat(wt); !tc.dirty && !os.IsNotExist(err) {
				t.Fatalf("clean worktree left behind: %v", err)
			}
		})
	}
}
