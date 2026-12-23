package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/gitcmd"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// A session that enters a worktree works there from then on. It used to be told
// so while its commands and commits went on in the main checkout, and the whole
// process moved, with all other sessions.
func TestSessionWorksInTheWorktreeItEnters(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := gitcmd.Command(context.Background(), args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(repo, "init", "-q", "-b", "main")
	git(repo, "config", "user.email", "test@example.com")
	git(repo, "config", "user.name", "Test")
	git(repo, "commit", "-q", "--allow-empty", "-m", "first")
	process, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	s := NewSession("", "", "test", tool.NewRegistry(tool.EnterWorktreeTool{}, tool.ExitWorktreeTool{}, tool.BashTool{}, tool.FileWriteTool{}, tool.GitTool{}))
	s.SetWorkingDir(repo)
	s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	call := func(name string, args map[string]any) string {
		t.Helper()
		result := executeTestTool(t, s, name, args)
		if result.isErr {
			t.Fatalf("%s %v: %s", name, args, result.output)
		}
		return result.output
	}

	worktree := filepath.Join(filepath.Dir(repo), "topic")
	call("EnterWorktree", map[string]any{"path": "../topic"})
	if got := s.WorkingDir(); got != worktree {
		t.Errorf("the session is in %s, want %s", got, worktree)
	}
	if got := call("Bash", map[string]any{"command": "pwd -P"}); !strings.Contains(got, worktree) {
		t.Errorf("a command runs in %s", got)
	}
	call("Write", map[string]any{"path": "a.txt", "content": "text\n"})
	call("Git", map[string]any{"subcommand": "add", "args": []any{"a.txt"}})
	call("Git", map[string]any{"subcommand": "commit", "args": []any{"-m", "second"}})
	if got := git(repo, "log", "-1", "--format=%s", "topic"); got != "second" {
		t.Errorf("the branch of the worktree ends with %q", got)
	}
	if got := git(repo, "log", "-1", "--format=%s", "main") + git(repo, "status", "--porcelain", "-uall"); got != "first" {
		t.Errorf("the main checkout is at %q", got)
	}

	call("ExitWorktree", nil)
	if got := s.WorkingDir(); got != repo {
		t.Errorf("the session is back in %s, want %s", got, repo)
	}
	if dir, err := os.Getwd(); err != nil || dir != process {
		t.Errorf("the process moved to %s (%v)", dir, err)
	}
}
