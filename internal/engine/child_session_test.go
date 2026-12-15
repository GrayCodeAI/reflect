package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(
			os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial commit")
	return repo
}

func TestChildSession_PersistsKeepsWorktreeHandsOffContextAndResumes(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	repo := initTempGitRepo(t)

	// Seed active spec + mockup in parent workspace for context handoff.
	slug := "game-characters-1"
	specDir := filepath.Join(repo, ".reflect", "specs", slug)
	mockDir := filepath.Join(specDir, "mockups")
	if err := os.MkdirAll(mockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(specDir, "spec.md"), []byte("# Characters Spec"), 0o600)
	_ = os.WriteFile(filepath.Join(mockDir, "sheet.html"), []byte("<h1>Hero Sheet</h1>"), 0o600)

	reg := tool.NewRegistry(tool.FileReadTool{}, tool.FileWriteTool{}, tool.AgentTool{}, tool.MultiAgentTool{})
	parent := NewSessionWithClient(OfflineChatClient(), "offline", "diagnostic", "Parent", reg, false)
	parent.SetWorkingDir(repo)
	parent.SetPersistID("parent-plan-1")
	parent.PermSvc().SetSpecSlug(slug)
	parent.WireAgentTool()

	res, err := parent.SpawnController().Spawn(context.Background(), agentcontracts.SpawnRequest{
		Description:  "Implement Character A",
		Prompt:       "Build Character A combat state",
		SubagentType: "general-purpose",
		Isolation:    "worktree",
		Branch:       "feat/character-a",
		ContextFiles: []string{"docs/combat.md"},
	})
	if err != nil {
		t.Fatalf("Spawn failed: %v", err)
	}
	if res.ChildSessionID == "" {
		t.Fatal("expected non-empty ChildSessionID")
	}
	if !res.WorktreeKept || res.WorktreePath == "" || res.WorktreeBranch != "feat/character-a" {
		t.Fatalf("expected kept worktree on branch feat/character-a, got %+v", res)
	}
	if _, err := os.Stat(res.WorktreePath); err != nil {
		t.Fatalf("expected kept worktree dir to exist on disk: %v", err)
	}

	// Verify durable child session was persisted with ParentSessionID and worktree CWD.
	saved, err := session.Load(res.ChildSessionID)
	if err != nil {
		t.Fatalf("load persisted child session %q failed: %v", res.ChildSessionID, err)
	}
	if saved.ParentSessionID != "parent-plan-1" || saved.DelegationDepth != 1 {
		t.Fatalf("unexpected lineage: parent=%q depth=%d", saved.ParentSessionID, saved.DelegationDepth)
	}
	if saved.CWD != res.WorktreePath {
		t.Fatalf("saved CWD=%q, want %q", saved.CWD, res.WorktreePath)
	}
	if len(saved.Messages) == 0 || !strings.Contains(saved.Messages[0].Content, "spec.md") || !strings.Contains(saved.Messages[0].Content, "sheet.html") || !strings.Contains(saved.Messages[0].Content, "docs/combat.md") {
		t.Fatalf("expected parent spec/mockup/explicit context handed off into child prompt, got: %+v", saved.Messages)
	}

	// Resume the child session with follow-up prompt — should reuse childID and preserved worktree CWD.
	res2, err := parent.SpawnController().Spawn(context.Background(), agentcontracts.SpawnRequest{
		Prompt:       "Add critical hit animation",
		SubagentType: "general-purpose",
		ResumeFrom:   res.ChildSessionID,
	})
	if err != nil {
		t.Fatalf("Resume spawn failed: %v", err)
	}
	if res2.ChildSessionID != res.ChildSessionID || res2.WorktreePath != res.WorktreePath {
		t.Fatalf("expected resume to reuse child ID and worktree: got %+v", res2)
	}
	saved2, err := session.Load(res.ChildSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved2.Messages) <= len(saved.Messages) {
		t.Fatalf("expected resumed session to append messages (%d -> %d)", len(saved.Messages), len(saved2.Messages))
	}

	// Verify KeepWorktree=false cleans up the worktree directory after completion.
	keepFalse := false
	resClean, err := parent.SpawnController().Spawn(context.Background(), agentcontracts.SpawnRequest{
		Description:  "Ephemeral check",
		Prompt:       "Quick check",
		SubagentType: "general-purpose",
		Isolation:    "worktree",
		KeepWorktree: &keepFalse,
	})
	if err != nil {
		t.Fatalf("ephemeral spawn failed: %v", err)
	}
	if resClean.WorktreeKept {
		t.Fatalf("expected WorktreeKept=false")
	}
	if _, err := os.Stat(resClean.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected ephemeral worktree removed, stat err=%v", err)
	}
}

func TestPlanMode_ChildSessionApprovalGate(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	repo := initTempGitRepo(t)

	reg := tool.NewRegistry(tool.FileReadTool{}, tool.FileWriteTool{}, tool.AgentTool{}, tool.MultiAgentTool{})
	parent := NewSessionWithClient(OfflineChatClient(), "offline", "diagnostic", "Planner", reg, false)
	parent.SetWorkingDir(repo)
	parent.SetPersistID("plan-parent-1")
	parent.WireAgentTool()

	if err := parent.SetWorkMode(WorkModePlan); err != nil {
		t.Fatal(err)
	}
	// Agent and MultiAgent must be allowed through workModeRestriction in Plan mode, blocked in Review mode.
	if reason := parent.Tools().workModeRestriction("Agent"); reason != "" {
		t.Fatalf("Plan mode unexpectedly blocked Agent: %s", reason)
	}
	if reason := parent.Tools().workModeRestriction("MultiAgent"); reason != "" {
		t.Fatalf("Plan mode unexpectedly blocked MultiAgent: %s", reason)
	}

	// 1. Read-only explore child runs in Plan mode with no approval prompt required.
	if _, err := parent.SpawnController().Spawn(context.Background(), agentcontracts.SpawnRequest{
		Prompt:       "Inspect architecture",
		SubagentType: "explore",
	}); err != nil {
		t.Fatalf("read-only explore child from Plan mode failed: %v", err)
	}

	// 2. Write-capable child fails closed when no PermissionFn is set.
	if _, err := parent.SpawnController().Spawn(context.Background(), agentcontracts.SpawnRequest{
		Description:  "Implement Character B",
		Prompt:       "Build Character B",
		SubagentType: "general-purpose",
	}); err == nil || !strings.Contains(err.Error(), "approval") {
		t.Fatalf("expected fail-closed approval error when PermissionFn is nil, got: %v", err)
	}

	// 3. Write-capable child denied when user rejects prompt.
	parent.SetPermissionFn(func(req safety.PermissionRequest) {
		if req.Response != nil {
			req.Response <- false
		}
	})
	if _, err := parent.SpawnController().Spawn(context.Background(), agentcontracts.SpawnRequest{
		Description:  "Implement Character B",
		Prompt:       "Build Character B",
		SubagentType: "general-purpose",
	}); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected denial error, got: %v", err)
	}

	// 4. Write-capable child succeeds when user approves, defaulting to isolated kept worktree.
	promptCount := 0
	parent.SetPermissionFn(func(req safety.PermissionRequest) {
		promptCount++
		if req.Response != nil {
			req.Response <- true
		}
	})
	res, err := parent.SpawnController().Spawn(context.Background(), agentcontracts.SpawnRequest{
		Description:  "Implement Character B",
		Prompt:       "Build Character B",
		SubagentType: "general-purpose",
	})
	if err != nil {
		t.Fatalf("approved Plan-mode child spawn failed: %v", err)
	}
	if promptCount == 0 {
		t.Fatal("expected explicit approval prompt before spawning write-capable child from Plan mode")
	}
	if !res.WorktreeKept || res.WorktreePath == "" || res.WorktreeBranch == "" {
		t.Fatalf("expected Plan-mode child to default into kept isolated worktree, got: %+v", res)
	}
	if parent.WorkMode() != WorkModePlan {
		t.Fatalf("parent should stay in Plan mode, got %s", parent.WorkMode())
	}

	// 5. Review mode still strictly blocks Agent/MultiAgent.
	if err := parent.SetWorkMode(WorkModeReview); err != nil {
		t.Fatal(err)
	}
	call := types.ToolCall{ID: "c1", Name: "Agent", Arguments: map[string]interface{}{"prompt": "x"}}
	execRes := parent.executeSingleTool(context.Background(), call, nil, 0, "")
	if !execRes.isErr || !strings.Contains(execRes.output, "read-only") {
		t.Fatalf("expected Review mode to block Agent, got: %+v", execRes)
	}
}
