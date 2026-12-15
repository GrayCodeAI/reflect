package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestConstitutionForPrompt_CachesContentAcrossCalls(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	slug := "cache-test-spec"
	specDir := filepath.Join(dir, ".reflect", "specs", slug)
	if err := os.MkdirAll(specDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(specDir, "constitution.md"), []byte("Rule 1: Keep it simple."), 0o600); err != nil {
		t.Fatal(err)
	}

	first := constitutionForPrompt(slug)
	second := constitutionForPrompt(slug)
	if !strings.Contains(first, "Rule 1: Keep it simple.") {
		t.Fatalf("first constitution read missing rule: %q", first)
	}
	if second != first {
		t.Fatalf("cached constitution read mismatch:\nfirst:  %q\nsecond: %q", first, second)
	}
}

func TestSpecStage_PromotesSpecToolsAndInjectsInterviewAndLearnings(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	registry := tool.NewRegistry(
		tool.FileReadTool{},
		tool.AskUserQuestionTool{},
		tool.ProposalTool{},
		tool.DesignTool{},
		tool.SpecInterviewTool{},
		tool.SpecifyTool{},
		tool.PlanTool{},
		tool.TasksTool{},
		tool.ApproveImplementationTool{},
		tool.ConstitutionTool{},
	)
	registry.EnableLazyModelSurface(EssentialModelTools)
	if registry.IsModelVisible("Proposal") || registry.IsModelVisible("Design") {
		t.Fatal("expected Proposal/Design to be hidden under default lazy surface")
	}

	s := NewSession("", "", "test", registry)
	slug := "interview-inject-spec"
	specDir := filepath.Join(dir, ".reflect", "specs", slug)
	if err := os.MkdirAll(specDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(specDir, "interview.md"), []byte("Decision: Use SQLite WAL mode"), 0o600)
	_ = os.WriteFile(filepath.Join(specDir, "learnings.md"), []byte("Prior attempt over-abstracted storage"), 0o600)

	s.PermSvc().SetSpecStage(safety.SpecStageProposal)
	s.PermSvc().SetSpecSlug(slug)

	opts := s.buildTurnOptions(turnContext{lastUserMsg: "build storage layer"})
	if !strings.Contains(opts.System, "AskUserQuestion") {
		t.Errorf("spec system prompt should reference AskUserQuestion, not AskUser")
	}
	if strings.Contains(opts.System, "`AskUser`") {
		t.Errorf("spec system prompt still contains stale `AskUser` reference")
	}
	if !strings.Contains(opts.System, "Decision: Use SQLite WAL mode") {
		t.Errorf("expected interview.md injected into spec system prompt")
	}
	if !strings.Contains(opts.System, "Prior attempt over-abstracted storage") {
		t.Errorf("expected learnings.md injected into spec system prompt")
	}

	visible := make(map[string]bool)
	for _, tl := range opts.Tools {
		visible[tl.Name] = true
	}
	for _, required := range []string{"Proposal", "Design", "SpecInterview", "Specify", "Plan", "Tasks", "ApproveImplementation", "Constitution"} {
		if !visible[required] {
			t.Errorf("expected spec tool %q to be promoted into opts.Tools during active /spec", required)
		}
	}
}

func TestSpecStageImplementing_InjectsPieceByPieceContextAndBridgesTasks(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	registry := tool.NewRegistry(
		tool.FileReadTool{},
		tool.ProposalTool{},
		tool.SpecifyTool{},
		tool.DesignTool{},
		tool.PlanTool{},
		tool.TasksTool{},
		tool.ApproveImplementationTool{},
		tool.SpecAdvancePhaseTool{},
		tool.SpecRestartTool{},
		tool.ConstitutionTool{},
	)
	registry.EnableLazyModelSurface(EssentialModelTools)

	s := NewSession("", "", "test", registry)
	s.SetPermissionFn(func(req safety.PermissionRequest) {
		if req.Response != nil {
			req.Response <- true
		}
	})

	slug := "piece-by-piece-spec"
	specDir := filepath.Join(dir, ".reflect", "specs", slug)
	if err := os.MkdirAll(specDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tasksMD := "## 1. Core\n- [ ] Build state machine\n\n## 2. UI\n- [ ] Add command handler\n"
	if err := os.WriteFile(filepath.Join(specDir, "tasks.md"), []byte(tasksMD), 0o600); err != nil {
		t.Fatal(err)
	}
	s.PermSvc().SetSpecStage(safety.SpecStageTasks)
	s.PermSvc().SetSpecSlug(slug)

	res := runSpecTool(t, s, "ApproveImplementation", map[string]interface{}{})
	if res.isErr {
		t.Fatalf("ApproveImplementation failed: %q", res.output)
	}
	if cur, total := s.PermSvc().SpecPhaseProgress(); cur != 1 || total != 2 {
		t.Fatalf("expected Phase 1/2 after approve, got %d/%d", cur, total)
	}

	// CompleteResult bridges tasks.md into the session TaskStore.
	seeded := s.Tools().seedApprovedSpecTasks(slug)
	// First call via CompleteResult may or may not have run (runSpecTool calls executeSingleTool directly);
	// verify tasks exist in store either way and no duplicates are created on repeat call.
	store, err := s.SessionTasks()
	if err != nil || store == nil {
		t.Fatalf("TaskStore unavailable: %v", err)
	}
	if len(store.List()) < 2 {
		t.Fatalf("expected at least 2 seeded tasks from tasks.md (seeded=%d), got %d", seeded, len(store.List()))
	}
	if dup := s.Tools().seedApprovedSpecTasks(slug); dup != 0 {
		t.Fatalf("expected 0 duplicate tasks on second seed, got %d", dup)
	}

	opts := s.buildTurnOptions(turnContext{lastUserMsg: "start phase 1"})
	if !strings.Contains(opts.System, "Active Spec Implementation (Piece-by-Piece Mode)") {
		t.Errorf("expected active spec build context in Implementing stage")
	}
	if !strings.Contains(opts.System, "Phase 1 of 2") || !strings.Contains(opts.System, "Build state machine") {
		t.Errorf("expected phase checkpoint and unchecked task in Implementing prompt:\n%s", opts.System)
	}
}

func TestSpecRestart_AlwaysPromptsAndResetsStageWhenApproved(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	registry := tool.NewRegistry(tool.SpecRestartTool{}, tool.ProposalTool{})
	s := NewSession("", "", "test", registry)
	s.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	slug := "restart-gate-spec"
	specDir := filepath.Join(dir, ".reflect", "specs", slug)
	if err := os.MkdirAll(specDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(specDir, "spec.md"), []byte("v1 spec"), 0o600)
	s.PermSvc().SetSpecStage(safety.SpecStageImplementing)
	s.PermSvc().SetSpecSlug(slug)

	// Deny first: even at AutonomyYOLO, SpecRestart must prompt and stay in Implementing on denial.
	prompted := 0
	s.SetPermissionFn(func(req safety.PermissionRequest) {
		prompted++
		if req.Response != nil {
			req.Response <- false
		}
	})
	deniedRes := runSpecTool(t, s, "SpecRestart", map[string]interface{}{"reason": "wrong abstraction"})
	if !deniedRes.isErr {
		t.Fatalf("expected denied SpecRestart to return error")
	}
	if prompted == 0 {
		t.Fatal("expected SpecRestart to prompt user even at AutonomyYOLO")
	}
	if s.PermSvc().SpecStage() != safety.SpecStageImplementing {
		t.Fatalf("expected stage unchanged after denial, got %v", s.PermSvc().SpecStage())
	}

	// Approve next: archives attempt, creates learnings.md, resets stage to Proposal with new slug.
	s.SetPermissionFn(func(req safety.PermissionRequest) {
		if req.Response != nil {
			req.Response <- true
		}
	})
	okRes := runSpecTool(t, s, "SpecRestart", map[string]interface{}{"reason": "wrong abstraction"})
	if okRes.isErr {
		t.Fatalf("approved SpecRestart failed: %q", okRes.output)
	}
	if s.PermSvc().SpecStage() != safety.SpecStageProposal {
		t.Fatalf("expected stage Proposal after SpecRestart, got %v", s.PermSvc().SpecStage())
	}
	if s.PermSvc().SpecSlug() != "restart-gate-spec-v2" {
		t.Fatalf("expected restarted slug restart-gate-spec-v2, got %q", s.PermSvc().SpecSlug())
	}
}
