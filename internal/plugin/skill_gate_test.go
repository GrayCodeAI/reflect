package plugin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
