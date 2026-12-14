package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestChildrenCommandAndResumeChildWorktree(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	childDir := filepath.Join(t.TempDir(), "wt-char-a")
	if err := os.MkdirAll(childDir, 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	parent := &session.Session{
		ID:        "parent-sess-1",
		Name:      "Planning Session",
		Model:     "test-model",
		Provider:  "test",
		CreatedAt: now,
		UpdatedAt: now,
	}
	childA := &session.Session{
		ID:              "child-char-a",
		ParentSessionID: "parent-sess-1",
		DelegationDepth: 1,
		Name:            "Implement Character A",
		BranchSummary:   "Implement Character A [branch: feat/char-a]",
		CWD:             childDir,
		Model:           "test-model",
		Provider:        "test",
		Messages:        []session.Message{{Role: "user", Content: "Build A"}},
		CreatedAt:       now.Add(time.Second),
		UpdatedAt:       now.Add(time.Second),
	}
	childB := &session.Session{
		ID:              "child-char-b",
		ParentSessionID: "parent-sess-1",
		DelegationDepth: 1,
		Name:            "Implement Character B",
		BranchSummary:   "Implement Character B [branch: feat/char-b]",
		Model:           "test-model",
		Provider:        "test",
		Messages:        []session.Message{{Role: "user", Content: "Build B"}},
		CreatedAt:       now.Add(2 * time.Second),
		UpdatedAt:       now.Add(2 * time.Second),
	}
	for _, s := range []*session.Session{parent, childA, childB} {
		if err := session.Save(s); err != nil {
			t.Fatalf("save %s: %v", s.ID, err)
		}
	}

	m := newTestChatModel()
	m.sessionID = "parent-sess-1"
	m.session.SetPersistID("parent-sess-1")

	next, _ := m.handleCommand("/children")
	cm := next.(*chatModel)
	if len(cm.messages) == 0 {
		t.Fatal("expected /children output message")
	}
	out := cm.messages[len(cm.messages)-1].content
	for _, want := range []string{"child-char-a", "child-char-b", "feat/char-a", "/resume"} {
		if !strings.Contains(out, want) {
			t.Errorf("/children output missing %q:\n%s", want, out)
		}
	}

	next, _ = cm.handleCommand("/children all")
	cm = next.(*chatModel)
	outAll := cm.messages[len(cm.messages)-1].content
	if !strings.Contains(outAll, "parent: parent-sess-1") || !strings.Contains(outAll, "child-char-a") {
		t.Errorf("/children all output missing parent/child info:\n%s", outAll)
	}

	// Resume child-char-a and verify CWD + PersistID updated to the child's worktree.
	next, _ = cm.handleCommand("/resume child-char-a")
	cm = next.(*chatModel)
	if cm.sessionID != "child-char-a" || cm.session.SessionID() != "child-char-a" {
		t.Fatalf("expected resumed child session ID, got m=%q s=%q", cm.sessionID, cm.session.SessionID())
	}
	if cm.session.WorkingDir() != childDir {
		t.Fatalf("expected WorkingDir=%q after resuming child, got %q", childDir, cm.session.WorkingDir())
	}
	lastMsg := cm.messages[len(cm.messages)-1].content
	if !strings.Contains(lastMsg, "parent: parent-sess-1") || !strings.Contains(lastMsg, childDir) {
		t.Fatalf("expected child lineage and worktree in resume banner: %q", lastMsg)
	}
}

func TestNativeToolPlugins_RegistersMultiAgent(t *testing.T) {
	seen := false
	for _, p := range nativeToolPlugins() {
		if p.tool != nil && p.tool.Name() == "MultiAgent" {
			seen = true
			if !p.eager {
				t.Fatal("expected MultiAgent registered as eager")
			}
		}
	}
	if !seen {
		t.Fatal("expected MultiAgent registered in nativeToolPlugins")
	}
}

func TestChatCommandCompositionValid(t *testing.T) {
	if err := validateChatCommandComposition(); err != nil {
		t.Fatalf("validateChatCommandComposition failed: %v", err)
	}
}

func TestChildrenCompareDiffMergeAndDrop(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	repo := t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(
			os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit(repo, "init", "-b", "main")
	runGit(repo, "config", "user.name", "Test")
	runGit(repo, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "init")

	wtPath, _, _, err := gitworktree.CreateWithBranch(t.Context(), repo, "feat/child-one")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtPath, "hero.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(wtPath, "add", "hero.go")
	runGit(wtPath, "commit", "-m", "add hero")

	now := time.Now().UTC()
	if err := session.Save(&session.Session{
		ID:              "child-wt-one",
		ParentSessionID: "parent-wt-root",
		Name:            "Hero slice",
		BranchSummary:   "Hero slice [branch: feat/child-one]",
		CWD:             wtPath,
		Model:           "test",
		Provider:        "test",
		Messages:        []session.Message{{Role: "user", Content: "build hero"}},
		CreatedAt:       now,
		UpdatedAt:       now,
	}); err != nil {
		t.Fatal(err)
	}

	m := newTestChatModel()
	m.sessionID = "parent-wt-root"
	m.session.SetPersistID("parent-wt-root")
	m.session.SetWorkingDir(repo)

	// Compare
	next, _ := m.handleCommand("/children compare")
	cm := next.(*chatModel)
	compareOut := cm.messages[len(cm.messages)-1].content
	if !strings.Contains(compareOut, "feat/child-one") || !strings.Contains(compareOut, "1 commit(s)") {
		t.Fatalf("unexpected /children compare output:\n%s", compareOut)
	}

	// Diff
	next, _ = cm.handleCommand("/children diff child-wt-one")
	cm = next.(*chatModel)
	diffOut := cm.messages[len(cm.messages)-1].content
	if !strings.Contains(diffOut, "hero.go") {
		t.Fatalf("unexpected /children diff output:\n%s", diffOut)
	}

	// Merge
	next, _ = cm.handleCommand("/children merge child-wt-one squash")
	cm = next.(*chatModel)
	if _, err := os.Stat(filepath.Join(repo, "hero.go")); err != nil {
		t.Fatalf("expected hero.go merged into repo: %v", err)
	}

	// Drop (force after squash merge because branch commit wasn't fast-forward ancestor)
	next, _ = cm.handleCommand("/children drop child-wt-one --force")
	cm = next.(*chatModel)
	if !strings.Contains(cm.messages[len(cm.messages)-1].content, "Removed") {
		t.Fatalf("expected Removed message after drop, got: %s", cm.messages[len(cm.messages)-1].content)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree removed, err=%v", err)
	}
}
