package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestParseSpecRunArgs(t *testing.T) {
	tokens, err := splitQuotedArgs(`--verify "go test ./..." --max 3 --retries=1 --best-of 2 --parallel --sandbox auto my-slug`)
	if err != nil {
		t.Fatalf("splitQuotedArgs: %v", err)
	}
	parsed, err := parseSpecRunArgs(tokens)
	if err != nil {
		t.Fatalf("parseSpecRunArgs: %v", err)
	}
	if parsed.verifyCmd != "go test ./..." || parsed.maxTasks != 3 || parsed.retries != 1 || parsed.bestOf != 2 || !parsed.parallel || parsed.sandbox != "auto" || parsed.slug != "my-slug" {
		t.Fatalf("unexpected parsed args: %+v", parsed)
	}

	if _, err := splitQuotedArgs(`--verify "unterminated`); err == nil {
		t.Fatal("expected unterminated quote error")
	}
	if _, err := parseSpecRunArgs([]string{"--max", "0"}); err == nil {
		t.Fatal("expected error for --max 0")
	}
}

func TestSpecRunSlashCommandAndDoneUpdate(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	repo := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	m := newTestChatModel()
	m.session = engine.NewSessionWithClient(engine.NewMockClientForTest(), "test", "mock-model", "system", tool.NewRegistry(), false)
	m.session.SetWorkingDir(repo)

	// Without any specs on disk, /spec run reports an actionable error.
	next, cmd := m.handleCommand("/spec run")
	cm := next.(*chatModel)
	if cmd != nil {
		t.Fatal("expected nil cmd when no spec exists")
	}
	if got := cm.messages[len(cm.messages)-1].content; !strings.Contains(got, "No active spec with tasks.md") {
		t.Fatalf("unexpected error message: %q", got)
	}

	// Seed a spec with one unchecked task and invoke /spec run --verify "true".
	specDir := filepath.Join(repo, ".reflect", "specs", "ralph-test")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tasksPath := filepath.Join(specDir, "tasks.md")
	if err := os.WriteFile(tasksPath, []byte("# Tasks\n- [ ] add widget\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cm.session.PermSvc().SetSpecSlug("ralph-test")

	next, cmd = cm.handleCommand(`/spec run --verify "true" --max 1`)
	cm = next.(*chatModel)
	if cmd == nil {
		t.Fatal("expected async tea.Cmd from /spec run")
	}

	msg := cmd()
	doneMsg, ok := msg.(specLoopDoneMsg)
	if !ok {
		t.Fatalf("expected specLoopDoneMsg, got %T", msg)
	}
	if doneMsg.err != nil || doneMsg.res.CompletedCount != 1 {
		t.Fatalf("unexpected loop result: %+v err=%v", doneMsg.res, doneMsg.err)
	}

	updated, _ := cm.Update(doneMsg)
	finalModel := updated.(chatModel)
	last := finalModel.messages[len(finalModel.messages)-1].content
	if !strings.Contains(last, "Completed: 1") {
		t.Fatalf("expected summary message in chat, got:\n%s", last)
	}

	after, err := os.ReadFile(tasksPath)
	if err != nil {
		t.Fatal(err)
	}
	tasks := spec.ParseTasks(string(after))
	if len(tasks) != 1 || !tasks[0].Completed {
		t.Fatalf("expected task checked off in tasks.md, got:\n%s", after)
	}
}

func TestSpecRootCommandRegistered(t *testing.T) {
	groupRootCommands()
	found, _, err := rootCmd.Find([]string{"spec", "run"})
	if err != nil {
		t.Fatalf("rootCmd.Find(spec run): %v", err)
	}
	if found == nil || found.Name() != "run" {
		t.Fatalf("expected 'run' subcommand, got %v", found)
	}
	if specCmd.GroupID != groupWorkflow {
		t.Fatalf("specCmd.GroupID = %q, want %q", specCmd.GroupID, groupWorkflow)
	}
	for _, flag := range []string{"slug", "verify", "max", "retries", "parallel", "sandbox", "repo", "model", "auto"} {
		if found.Flags().Lookup(flag) == nil {
			t.Errorf("missing expected flag --%s on reflect spec run", flag)
		}
	}
}

func runGitTestCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func TestSpecRestartDirtyRefusalAndStashRollback(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	repo := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	runGitTestCmd(t, repo, "init", "-b", "main")
	runGitTestCmd(t, repo, "config", "user.email", "test@example.com")
	runGitTestCmd(t, repo, "config", "user.name", "Reflect Test")
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, repo, "add", "app.go")
	runGitTestCmd(t, repo, "commit", "-m", "init")

	// Seed an active spec and dirty workspace file outside .reflect/.
	specDir := filepath.Join(repo, ".reflect", "specs", "my-app")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(specDir, "spec.md"), []byte("# My App\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\n// diverged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "extra.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := newTestChatModel()
	m.session = engine.NewSessionWithClient(engine.NewMockClientForTest(), "test", "mock-model", "system", tool.NewRegistry(), false)
	m.session.SetWorkingDir(repo)
	m.session.PermSvc().SetSpecSlug("my-app")

	// 1. Refuses restart when dirty without --stash or --keep-dirty.
	next, _ := m.handleCommand("/spec restart diverged")
	cm := next.(*chatModel)
	last := cm.messages[len(cm.messages)-1]
	if last.role != "error" || !strings.Contains(last.content, "--stash") {
		t.Fatalf("expected dirty guard refusal with --stash hint, got %+v", last)
	}
	if cm.session.PermSvc().SpecSlug() != "my-app" {
		t.Fatalf("spec slug should remain my-app after refused restart, got %q", cm.session.PermSvc().SpecSlug())
	}

	// 2. --stash shelves uncommitted workspace files (preserving .reflect/specs/my-app for archiving),
	// archives the spec, and records rollback details.
	next, _ = cm.handleCommand(`/spec restart --stash "wrong architecture"`)
	cm = next.(*chatModel)
	msg := cm.messages[len(cm.messages)-1].content
	if !strings.Contains(msg, "Shelved previous uncommitted changes onto git stash") {
		t.Fatalf("expected stash confirmation, got:\n%s", msg)
	}
	if _, err := os.Stat(filepath.Join(repo, "extra.go")); !os.IsNotExist(err) {
		t.Fatalf("expected untracked extra.go stashed cleanly, stat err=%v", err)
	}
	if cm.session.PermSvc().SpecSlug() == "my-app" || cm.session.PermSvc().SpecSlug() == "" {
		t.Fatalf("expected rotated spec slug after restart, got %q", cm.session.PermSvc().SpecSlug())
	}
	stashes := runGitTestCmd(t, repo, "stash", "list")
	if !strings.Contains(stashes, "reflect-spec-restart-my-app") {
		t.Fatalf("expected named stash entry, got:\n%s", stashes)
	}
}

func TestSpecMockupVerifyCommandValidation(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	repo := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	m := newTestChatModel()
	m.session = engine.NewSessionWithClient(engine.NewMockClientForTest(), "test", "mock-model", "system", tool.NewRegistry(), false)
	m.session.SetWorkingDir(repo)
	m.session.PermSvc().SetSpecSlug("empty-spec")

	// With no mockups directory yet, /spec mockup verify returns an actionable error message.
	next, _ := m.handleCommand("/spec mockup verify")
	cm := next.(*chatModel)
	last := cm.messages[len(cm.messages)-1]
	if last.role != "error" || !strings.Contains(last.content, "Mockup verification failed") {
		t.Fatalf("expected actionable verification failure with empty mockups, got %+v", last)
	}
}
