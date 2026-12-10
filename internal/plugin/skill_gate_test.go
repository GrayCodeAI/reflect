package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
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
	if got := byName["tidy-skill"]; !strings.Contains(got.Reason, "was not approved") || got.ReasonKind != QuarantineReasonApprovalDenied {
		t.Errorf("denied draft reason = %q kind = %q, want recorded denial", got.Reason, got.ReasonKind)
	}
	got := byName["bad-skill"]
	if got.Reason == "" || !strings.Contains(got.Reason, "description") {
		t.Errorf("lint-blocked draft reason = %q, want description finding", got.Reason)
	}
	if got.ReasonKind != QuarantineReasonLint {
		t.Errorf("lint-blocked draft kind = %q, want %q", got.ReasonKind, QuarantineReasonLint)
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

// readDraftMetaForTest loads the meta.json sidecar beside a draft
// SKILL.md path.
func readDraftMetaForTest(t *testing.T, draftPath string) QuarantineMeta {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(draftPath), quarantineMetaFile))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	var meta QuarantineMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("parse sidecar %q: %v", data, err)
	}
	return meta
}

func TestSaveNewSkillGated_WritesQuarantineMetaPerReasonKind(t *testing.T) {
	bad := "---\nname: Not Kebab!\n---\nbody without description\n"
	cases := []struct {
		name       string
		skillName  string
		content    string
		opts       SkillGateOptions
		wantKind   QuarantineReasonKind
		wantErrSub string
	}{
		{
			name:       "lint",
			skillName:  "Not Kebab!",
			content:    bad,
			opts:       SkillGateOptions{RequireApproval: true, Source: "lint-src", Approve: func(SkillApprovalRequest) (bool, error) { return true, nil }},
			wantKind:   QuarantineReasonLint,
			wantErrSub: "description",
		},
		{
			name:       "oversize",
			skillName:  "tidy-skill",
			content:    gatedSkillBody + strings.Repeat("x", MaxAutoSkillBytes),
			opts:       SkillGateOptions{Source: "oversize-src", Approve: func(SkillApprovalRequest) (bool, error) { return true, nil }},
			wantKind:   QuarantineReasonOversize,
			wantErrSub: "exceeds",
		},
		{
			name:       "approval-denied",
			skillName:  "tidy-skill",
			content:    gatedSkillBody,
			opts:       SkillGateOptions{RequireApproval: true, Source: "denied-src", Approve: func(SkillApprovalRequest) (bool, error) { return false, nil }},
			wantKind:   QuarantineReasonApprovalDenied,
			wantErrSub: "was not approved",
		},
		{
			name:       "missing-approver",
			skillName:  "tidy-skill",
			content:    gatedSkillBody,
			opts:       SkillGateOptions{RequireApproval: true, Source: "distiller"},
			wantKind:   QuarantineReasonMissingApprover,
			wantErrSub: "without an approver",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			result, err := SaveNewSkillGated(tc.skillName, tc.content, tc.opts)
			if err == nil || !result.Quarantined || result.Path == "" {
				t.Fatalf("gated save = %+v, %v; want quarantined with error", result, err)
			}
			meta := readDraftMetaForTest(t, result.Path)
			if meta.Reason != tc.wantKind {
				t.Errorf("meta reason = %q, want %q", meta.Reason, tc.wantKind)
			}
			if !strings.Contains(meta.Error, tc.wantErrSub) {
				t.Errorf("meta error = %q, want substring %q", meta.Error, tc.wantErrSub)
			}
			if meta.Source != tc.opts.Source {
				t.Errorf("meta source = %q, want %q", meta.Source, tc.opts.Source)
			}
			if meta.StagedAt.IsZero() {
				t.Error("meta staged_at must be recorded")
			}
			if strings.Contains(meta.Error, "# Tidy") || strings.Contains(meta.Error, "body without description") {
				t.Errorf("meta error must not embed skill content: %q", meta.Error)
			}
			// List surfaces the recorded reason verbatim.
			drafts, err := ListQuarantinedSkills()
			if err != nil || len(drafts) != 1 {
				t.Fatalf("list = %+v, %v; want one draft", drafts, err)
			}
			if drafts[0].Reason != meta.Error || drafts[0].ReasonKind != tc.wantKind || drafts[0].Source != tc.opts.Source || drafts[0].QuarantinedAt.IsZero() {
				t.Errorf("listed draft = %+v, meta = %+v", drafts[0], meta)
			}
		})
	}
}

func TestQuarantineMetaErrorBoundedAndRedacted(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	result, err := SaveNewSkillGated("tidy-skill", gatedSkillBody, SkillGateOptions{
		RequireApproval: true,
		Source:          "test",
		Approve: func(SkillApprovalRequest) (bool, error) {
			return false, fmt.Errorf("password=hunter2 %s", strings.Repeat("x", 2000))
		},
	})
	if !errors.Is(err, ErrSkillApprovalDenied) || !result.Quarantined {
		t.Fatalf("gated save = %+v, %v", result, err)
	}
	meta := readDraftMetaForTest(t, result.Path)
	if meta.Reason != QuarantineReasonApprovalDenied {
		t.Errorf("meta reason = %q, want approval-denied for approver errors", meta.Reason)
	}
	if n := len([]rune(meta.Error)); n > quarantineReasonMaxRunes {
		t.Errorf("meta error = %d runes, want <= %d", n, quarantineReasonMaxRunes)
	}
	if strings.Contains(meta.Error, "hunter2") || !strings.Contains(meta.Error, "[REDACTED]") {
		t.Errorf("meta error must redact credentials: %q", meta.Error)
	}
}

func TestListQuarantinedSkills_PrefersSidecarAndPromoteRelints(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	result, err := SaveNewSkillGated("tidy-skill", gatedSkillBody, SkillGateOptions{
		RequireApproval: true,
		Source:          "test-deny",
		Approve:         func(SkillApprovalRequest) (bool, error) { return false, nil },
	})
	if err == nil {
		t.Fatal("expected denial")
	}
	// Rewrite the draft so it now fails lint: the recorded denial must
	// still win in the list, but promotion must re-lint and refuse.
	if err := os.WriteFile(result.Path, []byte("---\nname: Not Kebab!\n---\nbody without description\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	drafts, err := ListQuarantinedSkills()
	if err != nil || len(drafts) != 1 {
		t.Fatalf("list = %+v, %v", drafts, err)
	}
	if !strings.Contains(drafts[0].Reason, "was not approved") || drafts[0].ReasonKind != QuarantineReasonApprovalDenied {
		t.Errorf("list must prefer sidecar, got %+v", drafts[0])
	}
	if strings.Contains(drafts[0].Reason, "description") {
		t.Errorf("list must not recompute over the sidecar: %q", drafts[0].Reason)
	}
	if _, promoted, err := PromoteQuarantinedSkill("tidy-skill"); !errors.Is(err, ErrSkillQuarantined) || promoted {
		t.Fatalf("promote of now-lint-blocked draft = promoted=%v err=%v, want lint refusal", promoted, err)
	}
	if _, statErr := os.Stat(result.Path); statErr != nil {
		t.Fatalf("blocked promote must leave the draft: %v", statErr)
	}
	if _, statErr := os.Stat(activeSkillPath(t, "tidy-skill")); !os.IsNotExist(statErr) {
		t.Fatal("blocked promote must not activate")
	}
}

func TestListQuarantinedSkills_CorruptAndMissingMetaFallback(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	draftPath, err := QuarantineSkill("bad-skill", "---\nname: Not Kebab!\n---\nbody without description\n")
	if err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(filepath.Dir(draftPath), quarantineMetaFile)

	checkFallback := func(step string, wantSidecarFields bool) {
		t.Helper()
		drafts, err := ListQuarantinedSkills()
		if err != nil || len(drafts) != 1 {
			t.Fatalf("%s: list = %+v, %v", step, drafts, err)
		}
		d := drafts[0]
		if !strings.Contains(d.Reason, "description") || d.ReasonKind != QuarantineReasonLint {
			t.Errorf("%s: reason = %q kind = %q, want lint", step, d.Reason, d.ReasonKind)
		}
		if wantSidecarFields && d.QuarantinedAt.IsZero() {
			t.Errorf("%s: valid sidecar must surface quarantined_at: %+v", step, d)
		}
		if !wantSidecarFields && (!d.QuarantinedAt.IsZero() || d.Source != "") {
			t.Errorf("%s: fallback must not surface sidecar fields: %+v", step, d)
		}
	}
	checkFallback("valid sidecar (inferred lint)", true)

	// Unknown kind is treated as corrupt.
	if err := os.WriteFile(metaPath, []byte(`{"reason":"bogus","error":"handwritten"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkFallback("unknown-kind sidecar", false)

	if err := os.WriteFile(metaPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkFallback("corrupt sidecar", false)

	if err := os.Remove(metaPath); err != nil {
		t.Fatal(err)
	}
	checkFallback("missing sidecar (legacy draft)", false)
}

func TestPromoteQuarantinedSkill_RemovesMetaSidecar(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	result, err := SaveNewSkillGated("tidy-skill", gatedSkillBody, SkillGateOptions{
		RequireApproval: true,
		Approve:         func(SkillApprovalRequest) (bool, error) { return false, nil },
	})
	if err == nil {
		t.Fatal("expected denial")
	}
	draftDir := filepath.Dir(result.Path)
	if _, err := os.Stat(filepath.Join(draftDir, quarantineMetaFile)); err != nil {
		t.Fatalf("sidecar missing before promote: %v", err)
	}
	path, promoted, err := PromoteQuarantinedSkill("tidy-skill")
	if err != nil || !promoted {
		t.Fatalf("promote = %q promoted=%v err=%v", path, promoted, err)
	}
	if _, err := os.Stat(draftDir); !os.IsNotExist(err) {
		t.Fatalf("draft dir (incl. meta.json) must be gone after promote, stat err=%v", err)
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
