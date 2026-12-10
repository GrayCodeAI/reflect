package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/spf13/cobra"
)

const quarantineTestSkillBody = `---
name: tidy-skill
description: Tidies things neatly
version: "1.0.0"
---

# Tidy

Do tidy things.
`

const quarantineBadSkillBody = "---\nname: Not Kebab!\n---\nbody without description\n"

// setupQuarantineDraft seeds a quarantined draft in a fresh state
// dir and returns the draft's SKILL.md path.
func setupQuarantineDraft(t *testing.T, name, body string) string {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	path, err := plugin.QuarantineSkill(name, body)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func quarantineActivePath(name string) string {
	return filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "skills", name, "SKILL.md")
}

func TestSkillsQuarantineListFormat(t *testing.T) {
	draftPath := setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
	if _, err := plugin.QuarantineSkill("bad-skill", quarantineBadSkillBody); err != nil {
		t.Fatal(err)
	}
	staged := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(draftPath, staged, staged); err != nil {
		t.Fatal(err)
	}

	drafts, err := plugin.ListQuarantinedSkills()
	if err != nil {
		t.Fatal(err)
	}
	out := formatQuarantinedSkills(drafts)
	for _, want := range []string{
		"tidy-skill",
		"bad-skill",
		filepath.Join(".quarantine", "tidy-skill", "SKILL.md"),
		"2026-01-02T", // staged date (time-of-day is zone-rendered)
		"lint-clean (awaiting approval)",
		"description", // lint-blocked reason for bad-skill
	} {
		if !strings.Contains(out, want) {
			t.Errorf("formatted list missing %q:\n%s", want, out)
		}
	}
	if got := formatQuarantinedSkills(nil); got != "No quarantined skills.\n" {
		t.Errorf("empty format = %q, want no-skills line", got)
	}
}

func TestSkillsQuarantinePromoteHeadlessNoYesRefuses(t *testing.T) {
	draftPath := setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)

	var out strings.Builder
	// canPrompt=false models a headless run; the piped "y" must not
	// be consumed as approval.
	_, err := promoteQuarantinedSkillCLI("tidy-skill", false, false, strings.NewReader("y\n"), &out)
	if !errors.Is(err, plugin.ErrSkillApprovalDenied) {
		t.Fatalf("err = %v, want ErrSkillApprovalDenied", err)
	}
	if !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("headless refusal should mention --yes, got %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("headless promote must not prompt, got %q", out.String())
	}
	if _, statErr := os.Stat(quarantineActivePath("tidy-skill")); !os.IsNotExist(statErr) {
		t.Fatal("headless promote without --yes must not activate")
	}
	if _, statErr := os.Stat(draftPath); statErr != nil {
		t.Fatalf("draft must stay quarantined: %v", statErr)
	}
}

func TestSkillsQuarantinePromoteYes(t *testing.T) {
	setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
	var out strings.Builder
	path, err := promoteQuarantinedSkillCLI("tidy-skill", true, false, strings.NewReader(""), &out)
	if err != nil {
		t.Fatalf("promote with --yes: %v", err)
	}
	if path != quarantineActivePath("tidy-skill") {
		t.Fatalf("promoted path = %q, want %q", path, quarantineActivePath("tidy-skill"))
	}
	if _, err := os.Stat(quarantineActivePath("tidy-skill")); err != nil {
		t.Fatalf("promoted skill not active: %v", err)
	}
	if drafts, _ := plugin.ListQuarantinedSkills(); len(drafts) != 0 {
		t.Fatalf("drafts after promote = %+v, want none", drafts)
	}
}

func TestSkillsQuarantinePromoteInteractive(t *testing.T) {
	t.Run("approve", func(t *testing.T) {
		setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
		var out strings.Builder
		if _, err := promoteQuarantinedSkillCLI("tidy-skill", false, true, strings.NewReader("y\n"), &out); err != nil {
			t.Fatalf("interactive approve: %v", err)
		}
		if !strings.Contains(out.String(), "tidy-skill") {
			t.Fatalf("prompt should name the skill, got %q", out.String())
		}
		if _, err := os.Stat(quarantineActivePath("tidy-skill")); err != nil {
			t.Fatalf("approved skill not active: %v", err)
		}
	})
	t.Run("deny", func(t *testing.T) {
		draftPath := setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
		var out strings.Builder
		_, err := promoteQuarantinedSkillCLI("tidy-skill", false, true, strings.NewReader("n\n"), &out)
		if !errors.Is(err, plugin.ErrSkillApprovalDenied) {
			t.Fatalf("err = %v, want ErrSkillApprovalDenied", err)
		}
		if _, statErr := os.Stat(draftPath); statErr != nil {
			t.Fatalf("denied draft must stay quarantined: %v", statErr)
		}
	})
}

func TestSkillsQuarantinePromoteLintFailRefuses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		yes       bool
		canPrompt bool
	}{
		{name: "with --yes", yes: true},
		{name: "interactive approval offered", canPrompt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draftPath := setupQuarantineDraft(t, "bad-skill", quarantineBadSkillBody)
			var out strings.Builder
			_, err := promoteQuarantinedSkillCLI("bad-skill", tc.yes, tc.canPrompt, strings.NewReader("y\n"), &out)
			if !errors.Is(err, plugin.ErrSkillQuarantined) {
				t.Fatalf("err = %v, want ErrSkillQuarantined", err)
			}
			if out.Len() != 0 {
				t.Fatalf("lint failure must refuse before prompting, got %q", out.String())
			}
			if _, statErr := os.Stat(draftPath); statErr != nil {
				t.Fatalf("lint-blocked draft must stay quarantined: %v", statErr)
			}
			if _, statErr := os.Stat(quarantineActivePath("bad-skill")); !os.IsNotExist(statErr) {
				t.Fatal("lint-blocked draft must not activate")
			}
		})
	}
}

func TestSkillsQuarantinePromoteMissing(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	var out strings.Builder
	_, err := promoteQuarantinedSkillCLI("nope", true, false, strings.NewReader(""), &out)
	if err == nil || !strings.Contains(err.Error(), "no quarantined draft") {
		t.Fatalf("err = %v, want no-quarantined-draft", err)
	}
}

func TestSkillsQuarantineRemove(t *testing.T) {
	t.Run("declined confirmation keeps draft", func(t *testing.T) {
		draftPath := setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
		removed, err := removeQuarantinedSkillCLI("tidy-skill", false, func(prompt string) (bool, error) {
			if !strings.Contains(prompt, "tidy-skill") {
				t.Errorf("confirm prompt should name the draft, got %q", prompt)
			}
			return false, nil
		})
		if err != nil || removed {
			t.Fatalf("removed=%v err=%v, want cancelled", removed, err)
		}
		if _, statErr := os.Stat(draftPath); statErr != nil {
			t.Fatalf("declined draft must remain: %v", statErr)
		}
	})
	t.Run("confirmed confirmation removes draft", func(t *testing.T) {
		draftPath := setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
		removed, err := removeQuarantinedSkillCLI("tidy-skill", false, func(string) (bool, error) { return true, nil })
		if err != nil || !removed {
			t.Fatalf("removed=%v err=%v, want removed", removed, err)
		}
		if _, statErr := os.Stat(draftPath); !os.IsNotExist(statErr) {
			t.Fatal("confirmed draft must be removed")
		}
	})
	t.Run("--yes skips confirmation", func(t *testing.T) {
		setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
		removed, err := removeQuarantinedSkillCLI("tidy-skill", true, func(string) (bool, error) {
			return false, fmt.Errorf("confirm must not run with --yes")
		})
		if err != nil || !removed {
			t.Fatalf("removed=%v err=%v, want removed via --yes", removed, err)
		}
	})
	t.Run("headless confirmDestructive refuses", func(t *testing.T) {
		draftPath := setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
		previous := quietFlag
		quietFlag = true
		defer func() { quietFlag = previous }()

		removed, err := removeQuarantinedSkillCLI("tidy-skill", false, confirmDestructive)
		if err == nil {
			t.Fatal("headless remove without --yes must fail closed")
		}
		if removed {
			t.Fatal("headless remove must not report removed")
		}
		if _, statErr := os.Stat(draftPath); statErr != nil {
			t.Fatalf("headless-refused draft must remain: %v", statErr)
		}
	})
}

func TestSkillsQuarantineCommandWiring(t *testing.T) {
	var quarantine *cobra.Command
	for _, c := range skillsCmd.Commands() {
		if c.Name() == "quarantine" {
			quarantine = c
		}
	}
	if quarantine == nil {
		t.Fatal("skills quarantine command not registered under skills")
	}
	byName := map[string]*cobra.Command{}
	for _, c := range quarantine.Commands() {
		byName[c.Name()] = c
	}
	for _, want := range []string{"list", "promote", "remove"} {
		if byName[want] == nil {
			t.Errorf("skills quarantine %s missing", want)
		}
	}
	if byName["promote"] != nil && byName["promote"].Flags().Lookup("yes") == nil {
		t.Error("skills quarantine promote is missing --yes")
	}
	if byName["remove"] != nil && byName["remove"].Flags().Lookup("yes") == nil {
		t.Error("skills quarantine remove is missing --yes")
	}
	if byName["list"] != nil && byName["list"].Flags().Lookup("json") == nil {
		t.Error("skills quarantine list is missing --json")
	}
	if byName["promote"] != nil && byName["promote"].Flags().Lookup("json") == nil {
		t.Error("skills quarantine promote is missing --json")
	}
	if byName["remove"] != nil && byName["remove"].Flags().Lookup("json") == nil {
		t.Error("skills quarantine remove is missing --json")
	}
}

func TestSkillsQuarantineListRunE(t *testing.T) {
	setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)

	var buf bytes.Buffer
	skillsQuarantineListCmd.SetOut(&buf)
	defer skillsQuarantineListCmd.SetOut(os.Stdout)
	if err := skillsQuarantineListCmd.RunE(skillsQuarantineListCmd, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "tidy-skill") {
		t.Fatalf("list RunE output = %q, want draft name", buf.String())
	}
}

func TestSkillsQuarantinePromoteRunEHeadlessRefuses(t *testing.T) {
	draftPath := setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)

	origTTY := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	defer func() { stdinIsTerminal = origTTY }()

	var buf bytes.Buffer
	skillsQuarantinePromoteCmd.SetOut(&buf)
	skillsQuarantinePromoteCmd.SetIn(strings.NewReader("y\n"))
	defer func() {
		skillsQuarantinePromoteCmd.SetOut(os.Stdout)
		skillsQuarantinePromoteCmd.SetIn(os.Stdin)
	}()
	err := skillsQuarantinePromoteCmd.RunE(skillsQuarantinePromoteCmd, []string{"tidy-skill"})
	if !errors.Is(err, plugin.ErrSkillApprovalDenied) {
		t.Fatalf("err = %v, want ErrSkillApprovalDenied", err)
	}
	if _, statErr := os.Stat(quarantineActivePath("tidy-skill")); !os.IsNotExist(statErr) {
		t.Fatal("headless RunE promote must not activate")
	}
	if _, statErr := os.Stat(draftPath); statErr != nil {
		t.Fatalf("draft must stay quarantined: %v", statErr)
	}
}

func TestSkillsQuarantineListShowsRecordedReason(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	if _, err := plugin.SaveNewSkillGated("tidy-skill", quarantineTestSkillBody, plugin.SkillGateOptions{
		RequireApproval: true,
		Source:          "test-source",
		Approve:         func(plugin.SkillApprovalRequest) (bool, error) { return false, nil },
	}); err == nil {
		t.Fatal("expected denial")
	}

	drafts, err := plugin.ListQuarantinedSkills()
	if err != nil || len(drafts) != 1 {
		t.Fatalf("list = %+v, %v", drafts, err)
	}
	out := formatQuarantinedSkills(drafts)
	for _, want := range []string{"was not approved", "(source: test-source)"} {
		if !strings.Contains(out, want) {
			t.Errorf("formatted list missing recorded reason %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "lint-clean (awaiting approval)") {
		t.Errorf("recorded denial must not be labelled awaiting approval:\n%s", out)
	}

	var buf bytes.Buffer
	if err := printQuarantinedSkills(&buf, true); err != nil {
		t.Fatal(err)
	}
	var decoded []plugin.QuarantinedSkill
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("list --json output %q: %v", buf.String(), err)
	}
	if len(decoded) != 1 || decoded[0].ReasonKind != plugin.QuarantineReasonApprovalDenied || decoded[0].Source != "test-source" || decoded[0].QuarantinedAt.IsZero() {
		t.Errorf("list --json record = %+v, want recorded denial fields", decoded)
	}
}

func setQuarantineFlagsForTest(t *testing.T, cmd *cobra.Command, values map[string]string) {
	t.Helper()
	for name, value := range values {
		if err := cmd.Flags().Set(name, value); err != nil {
			t.Fatalf("set --%s=%s: %v", name, value, err)
		}
		name := name
		t.Cleanup(func() { _ = cmd.Flags().Set(name, "false") })
	}
}

func TestSkillsQuarantinePromoteRunEJSON(t *testing.T) {
	setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
	setQuarantineFlagsForTest(t, skillsQuarantinePromoteCmd, map[string]string{"yes": "true", "json": "true"})

	var buf bytes.Buffer
	skillsQuarantinePromoteCmd.SetOut(&buf)
	skillsQuarantinePromoteCmd.SetIn(strings.NewReader(""))
	defer func() {
		skillsQuarantinePromoteCmd.SetOut(os.Stdout)
		skillsQuarantinePromoteCmd.SetIn(os.Stdin)
	}()
	if err := skillsQuarantinePromoteCmd.RunE(skillsQuarantinePromoteCmd, []string{"tidy-skill"}); err != nil {
		t.Fatal(err)
	}
	var decoded quarantinePromoteJSON
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("promote --json output %q: %v", buf.String(), err)
	}
	if !decoded.Promoted || decoded.Name != "tidy-skill" || decoded.Path != quarantineActivePath("tidy-skill") {
		t.Errorf("promote --json = %+v", decoded)
	}
	if _, err := os.Stat(quarantineActivePath("tidy-skill")); err != nil {
		t.Fatalf("promoted skill not active: %v", err)
	}
}

func TestSkillsQuarantineRemoveRunEJSON(t *testing.T) {
	draftPath := setupQuarantineDraft(t, "tidy-skill", quarantineTestSkillBody)
	setQuarantineFlagsForTest(t, skillsQuarantineRemoveCmd, map[string]string{"yes": "true", "json": "true"})

	var buf bytes.Buffer
	skillsQuarantineRemoveCmd.SetOut(&buf)
	defer skillsQuarantineRemoveCmd.SetOut(os.Stdout)
	if err := skillsQuarantineRemoveCmd.RunE(skillsQuarantineRemoveCmd, []string{"tidy-skill"}); err != nil {
		t.Fatal(err)
	}
	var decoded quarantineRemoveJSON
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("remove --json output %q: %v", buf.String(), err)
	}
	if !decoded.Removed || decoded.Name != "tidy-skill" || decoded.Path != draftPath {
		t.Errorf("remove --json = %+v, want removed draft path %q", decoded, draftPath)
	}
	if _, err := os.Stat(draftPath); !os.IsNotExist(err) {
		t.Fatal("removed draft must be gone")
	}
}
