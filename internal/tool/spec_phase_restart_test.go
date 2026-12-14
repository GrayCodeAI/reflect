package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpecAdvancePhaseTool_ChecksUncheckedAndAdvances(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	slug := "phase-spec-1"
	specPath := filepath.Join(dir, ".reflect", "specs", slug)
	if err := os.MkdirAll(specPath, 0o700); err != nil {
		t.Fatal(err)
	}
	tasksFile := filepath.Join(specPath, "tasks.md")
	tasksMD := "## 1. Core Model\n- [ ] Build schema\n\n## 2. API Layer\n- [ ] Add endpoints\n"
	if err := os.WriteFile(tasksFile, []byte(tasksMD), 0o600); err != nil {
		t.Fatal(err)
	}

	cur, total := 1, 2
	ctx := WithToolContext(context.Background(), &ToolContext{
		SpecSlugGet:  func() string { return slug },
		SpecPhaseGet: func() (int, int) { return cur, total },
		SpecPhaseAdvance: func() (int, int) {
			if cur < total {
				cur++
			}
			return cur, total
		},
	})

	// Refuses to advance while Phase 1 has unchecked item.
	raw, _ := json.Marshal(SpecAdvancePhaseInput{Action: "advance"})
	out, err := (SpecAdvancePhaseTool{}).Execute(ctx, raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cur != 1 || !strings.Contains(out, "still has 1 unchecked task") {
		t.Fatalf("expected warning and cur=1, got cur=%d out=%q", cur, out)
	}

	// Mark Phase 1 complete and advance to Phase 2.
	tasksDone := "## 1. Core Model\n- [x] Build schema\n\n## 2. API Layer\n- [ ] Add endpoints\n"
	if err := os.WriteFile(tasksFile, []byte(tasksDone), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = (SpecAdvancePhaseTool{}).Execute(ctx, raw)
	if err != nil {
		t.Fatalf("advance failed: %v", err)
	}
	if cur != 2 || !strings.Contains(out, "Advanced to Phase 2/2") || !strings.Contains(out, "Add endpoints") {
		t.Fatalf("expected Phase 2/2 advance, got cur=%d out=%q", cur, out)
	}
}

func TestSpecRestartTool_ArchivesAndRestartsStage(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })

	slug := "diverged-spec-1"
	specPath := filepath.Join(dir, ".reflect", "specs", slug)
	if err := os.MkdirAll(specPath, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(specPath, "spec.md"), []byte("old spec"), 0o600)

	restartedSlug := ""
	ctx := WithToolContext(context.Background(), &ToolContext{
		SpecSlugGet:      func() string { return slug },
		SpecSlugSet:      func(s string) { slug = s },
		SpecRestartStage: func(s string) { restartedSlug = s; slug = s },
	})

	raw, _ := json.Marshal(SpecRestartInput{
		Reason:      "State machine got tangled",
		WhatWorked:  "CLI command layout",
		Constraints: "Keep state flat",
	})
	out, err := (SpecRestartTool{}).Execute(ctx, raw)
	if err != nil {
		t.Fatalf("SpecRestart failed: %v", err)
	}
	if restartedSlug != "diverged-spec-1-v2" {
		t.Fatalf("expected restartedSlug=diverged-spec-1-v2, got %q", restartedSlug)
	}
	if !strings.Contains(out, "learnings.md") {
		t.Fatalf("expected learnings.md in output: %s", out)
	}
}
