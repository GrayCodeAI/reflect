package plugin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const gatedSkillBody = `---
name: tidy-skill
description: Tidies things neatly
version: "1.0.0"
---

# Tidy

Do tidy things.
`

func activeSkillPath(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "skills", name, "SKILL.md")
}

func TestSaveNewSkillGated_ApproveActivates(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	result, err := SaveNewSkillGated("tidy-skill", gatedSkillBody, SkillGateOptions{
		RequireApproval: true,
		Source:          "test",
		Approve: func(req SkillApprovalRequest) (bool, error) {
			if req.Name != "tidy-skill" {
				t.Errorf("approver req name = %q", req.Name)
			}
			return true, nil
		},
	})
	if err != nil {
		t.Fatalf("gated save: %v", err)
	}
	if result.Quarantined {
		t.Fatal("approved skill must not be quarantined")
	}
	if _, err := os.Stat(activeSkillPath(t, "tidy-skill")); err != nil {
		t.Fatalf("active skill missing: %v", err)
	}
}

func TestSaveNewSkillGated_DenyQuarantinesNotActive(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	result, err := SaveNewSkillGated("tidy-skill", gatedSkillBody, SkillGateOptions{
		RequireApproval: true,
		Source:          "test",
		Approve:         func(SkillApprovalRequest) (bool, error) { return false, nil },
	})
	if !errors.Is(err, ErrSkillApprovalDenied) {
		t.Fatalf("err = %v, want ErrSkillApprovalDenied", err)
	}
	if !result.Quarantined || result.Path == "" {
		t.Fatalf("result = %+v, want quarantined path", result)
	}
	if _, statErr := os.Stat(activeSkillPath(t, "tidy-skill")); !os.IsNotExist(statErr) {
		t.Fatalf("denied skill must not be active, stat err = %v", statErr)
	}
	if _, statErr := os.Stat(result.Path); statErr != nil {
		t.Fatalf("quarantine draft missing: %v", statErr)
	}
	if !strings.Contains(result.Path, ".quarantine") {
		t.Fatalf("draft path = %q, want under .quarantine", result.Path)
	}
	// Quarantined drafts are inert: not visible as active skills.
	for _, s := range LoadSmartSkills([]string{filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "skills")}) {
		if s.Name == "tidy-skill" {
			t.Fatal("quarantined skill leaked into active skill list")
		}
	}
}

func TestSaveNewSkillGated_NoApproverFailsClosed(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	result, err := SaveNewSkillGated("tidy-skill", gatedSkillBody, SkillGateOptions{
		RequireApproval: true,
		Source:          "distiller",
	})
	if !errors.Is(err, ErrSkillApprovalMissing) {
		t.Fatalf("err = %v, want ErrSkillApprovalMissing", err)
	}
	if !result.Quarantined {
		t.Fatalf("result = %+v, want quarantined", result)
	}
	if _, statErr := os.Stat(activeSkillPath(t, "tidy-skill")); !os.IsNotExist(statErr) {
		t.Fatal("skill without approver must not activate")
	}
}

func TestSaveNewSkillGated_LintBlocksBadFrontmatter(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	bad := "---\nname: Not Kebab!\n---\nbody without description\n"
	result, err := SaveNewSkillGated("Not Kebab!", bad, SkillGateOptions{
		RequireApproval: true,
		Source:          "test",
		Approve:         func(SkillApprovalRequest) (bool, error) { return true, nil },
	})
	if !errors.Is(err, ErrSkillQuarantined) {
		t.Fatalf("err = %v, want ErrSkillQuarantined", err)
	}
	if !result.Quarantined {
		t.Fatalf("result = %+v", result)
	}
}

func TestSaveNewSkillGated_OversizedQuarantined(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	huge := gatedSkillBody + strings.Repeat("x", MaxAutoSkillBytes)
	result, err := SaveNewSkillGated("tidy-skill", huge, SkillGateOptions{
		Approve: func(SkillApprovalRequest) (bool, error) { return true, nil },
	})
	if !errors.Is(err, ErrSkillQuarantined) {
		t.Fatalf("err = %v, want ErrSkillQuarantined for oversized", err)
	}
	if !result.Quarantined {
		t.Fatalf("result = %+v", result)
	}
}

func TestPromoteQuarantinedSkill(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	if _, err := SaveNewSkillGated("tidy-skill", gatedSkillBody, SkillGateOptions{
		RequireApproval: true,
		Approve:         func(SkillApprovalRequest) (bool, error) { return false, nil },
	}); err == nil {
		t.Fatal("expected denial")
	}
	path, promoted, err := PromoteQuarantinedSkill("tidy-skill")
	if err != nil || !promoted {
		t.Fatalf("promote = %q promoted=%v err=%v", path, promoted, err)
	}
	if _, err := os.Stat(activeSkillPath(t, "tidy-skill")); err != nil {
		t.Fatalf("promoted skill not active: %v", err)
	}
}

func TestListQuarantinedSkills(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())

	drafts, err := ListQuarantinedSkills()
	if err != nil || len(drafts) != 0 {
		t.Fatalf("empty list = %v, %v; want none, nil", drafts, err)
	}

	// Lint-clean draft quarantined by denial: no blocking reason.
	if _, err := SaveNewSkillGated("tidy-skill", gatedSkillBody, SkillGateOptions{
		RequireApproval: true,
		Approve:         func(SkillApprovalRequest) (bool, error) { return false, nil },
	}); err == nil {
		t.Fatal("expected denial")
	}
	// Lint-blocked draft: reason must surface the blocking finding.
	badPath, err := QuarantineSkill("bad-skill", "---\nname: Not Kebab!\n---\nbody without description\n")
	if err != nil {
		t.Fatal(err)
	}
	staged := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(badPath, staged, staged); err != nil {
		t.Fatal(err)
	}

	drafts, err = ListQuarantinedSkills()
	if err != nil {
		t.Fatal(err)
	}
	if len(drafts) != 2 {
		t.Fatalf("drafts = %+v, want 2", drafts)
	}
	byName := make(map[string]QuarantinedSkill, len(drafts))
	for _, d := range drafts {
		byName[d.Name] = d
		if !strings.Contains(d.Path, ".quarantine") || d.StagedAt.IsZero() {
			t.Errorf("draft %+v missing path/staged time", d)
		}
	}
	if got := byName["tidy-skill"]; got.Reason != "" {
		t.Errorf("lint-clean draft reason = %q, want empty", got.Reason)
	}
	got := byName["bad-skill"]
	if got.Reason == "" || !strings.Contains(got.Reason, "description") {
		t.Errorf("lint-blocked draft reason = %q, want description finding", got.Reason)
	}
	if !got.StagedAt.Equal(staged) {
		t.Errorf("staged = %v, want %v", got.StagedAt, staged)
	}
}

func TestPromoteQuarantinedSkillGated_LintFailRefusesBeforeApproval(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	draftPath, err := QuarantineSkill("bad-skill", "---\nname: Not Kebab!\n---\nbody without description\n")
	if err != nil {
		t.Fatal(err)
	}
	approverCalled := false
	result, err := PromoteQuarantinedSkillGated("bad-skill", SkillGateOptions{
		RequireApproval: true,
		Source:          "test",
		Approve: func(SkillApprovalRequest) (bool, error) {
			approverCalled = true
			return true, nil
		},
	})
	if !errors.Is(err, ErrSkillQuarantined) {
		t.Fatalf("err = %v, want ErrSkillQuarantined", err)
	}
	if approverCalled {
		t.Fatal("approver must not run for a lint-blocked draft")
	}
	if !result.Quarantined || result.Path != draftPath {
		t.Fatalf("result = %+v, want quarantined draft path %q", result, draftPath)
	}
	if _, statErr := os.Stat(draftPath); statErr != nil {
		t.Fatalf("lint-blocked draft must stay quarantined: %v", statErr)
	}
	if _, statErr := os.Stat(activeSkillPath(t, "bad-skill")); !os.IsNotExist(statErr) {
		t.Fatal("lint-blocked draft must not activate")
	}
}

func TestPromoteQuarantinedSkillGated_ApprovalGate(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	if _, err := QuarantineSkill("tidy-skill", gatedSkillBody); err != nil {
		t.Fatal(err)
	}

	// No approver with RequireApproval fails closed.
	if _, err := PromoteQuarantinedSkillGated("tidy-skill", SkillGateOptions{RequireApproval: true, Source: "test"}); !errors.Is(err, ErrSkillApprovalMissing) {
		t.Fatalf("no-approver err = %v, want ErrSkillApprovalMissing", err)
	}
	// Denial leaves the draft and does not activate.
	if _, err := PromoteQuarantinedSkillGated("tidy-skill", SkillGateOptions{
		RequireApproval: true,
		Source:          "test",
		Approve:         func(SkillApprovalRequest) (bool, error) { return false, nil },
	}); !errors.Is(err, ErrSkillApprovalDenied) {
		t.Fatalf("denied err = %v, want ErrSkillApprovalDenied", err)
	}
	if _, err := os.Stat(activeSkillPath(t, "tidy-skill")); !os.IsNotExist(err) {
		t.Fatal("denied draft must not activate")
	}
	// Approval promotes and removes the draft.
	result, err := PromoteQuarantinedSkillGated("tidy-skill", SkillGateOptions{
		RequireApproval: true,
		Source:          "test",
		Approve:         func(SkillApprovalRequest) (bool, error) { return true, nil },
	})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if result.Quarantined {
		t.Fatal("promoted result must not be quarantined")
	}
	if _, err := os.Stat(activeSkillPath(t, "tidy-skill")); err != nil {
		t.Fatalf("promoted skill not active: %v", err)
	}
	if drafts, _ := ListQuarantinedSkills(); len(drafts) != 0 {
		t.Fatalf("drafts after promote = %+v, want none", drafts)
	}
}

func TestRemoveQuarantinedSkill(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	if _, err := QuarantineSkill("tidy-skill", gatedSkillBody); err != nil {
		t.Fatal(err)
	}
	if err := RemoveQuarantinedSkill("tidy-skill"); err != nil {
		t.Fatal(err)
	}
	if drafts, _ := ListQuarantinedSkills(); len(drafts) != 0 {
		t.Fatalf("drafts after remove = %+v, want none", drafts)
	}
	if err := RemoveQuarantinedSkill("tidy-skill"); err == nil {
		t.Fatal("removing a missing draft must error")
	}
	if err := RemoveQuarantinedSkill("!!!"); err == nil {
		t.Fatal("removing an invalid name must error")
	}
}

func TestSanitizeSkillName(t *testing.T) {
	cases := map[string]string{
		"Go Review!":   "go-review",
		"  spaced  ":   "spaced",
		"UPPER_case-1": "upper-case-1",
		"!!!":          "",
	}
	for in, want := range cases {
		if got := SanitizeSkillName(in); got != want {
			t.Errorf("SanitizeSkillName(%q) = %q, want %q", in, got, want)
		}
	}
}
