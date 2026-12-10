package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/lifecycle"
)

// fakeSkillDistillerChat stands in for the session LLM call: it only
// answers the distiller prompt for the auth-refactor fixture goal.
func fakeSkillDistillerChat(calls *int) func(string) (string, error) {
	return func(prompt string) (string, error) {
		*calls++
		if !strings.Contains(prompt, "Refactor the auth module") {
			return "", errors.New("unexpected prompt: " + prompt)
		}
		return `{"name":"Auth Refactor","description":"Refactors auth modules safely","steps":["Read auth code","Edit middleware"],"tools":["Read","Edit"],"patterns":["table tests"]}`, nil
	}
}

func skillDistillationSettings(enabled bool) reflectconfig.Settings {
	return reflectconfig.Settings{SkillDistillation: reflectconfig.BoolPtr(enabled)}
}

func complexAuthOutcome() lifecycle.SessionOutcome {
	return lifecycle.SessionOutcome{
		Success:      true,
		TaskGoal:     "Refactor the auth module",
		FilesChanged: []string{"auth.go", "middleware.go"},
		ToolsUsed:    []string{"Read", "Edit"},
	}
}

func assertSkillNotActiveQuarantined(t *testing.T, stateDir string) {
	t.Helper()
	active := filepath.Join(stateDir, "skills", "auth-refactor", "SKILL.md")
	if _, err := os.Stat(active); !os.IsNotExist(err) {
		t.Fatalf("distilled skill must not be active, stat err = %v", err)
	}
	draft := filepath.Join(stateDir, "skills", ".quarantine", "auth-refactor", "SKILL.md")
	if _, err := os.Stat(draft); err != nil {
		t.Fatalf("quarantine draft missing: %v", err)
	}
}

// TestSkillDistillationOff_NoStoreConstructed proves the default-off
// wiring: with the setting unset, no SkillStore is built, the chat seam
// is never invoked, and nothing is written.
func TestSkillDistillationOff_NoStoreConstructed(t *testing.T) {
	t.Setenv("REFLECT_SKILL_DISTILLATION", "")
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	calls := 0
	sess := engine.NewSession("test", "test-model", "system", nil)
	store := skillDistillationStore(sess, reflectconfig.Settings{}, skillApprovalFromAskUser(sess), fakeSkillDistillerChat(&calls))
	if store != nil {
		t.Fatalf("disabled skill distillation must construct no store, got %T", store)
	}
	if calls != 0 {
		t.Fatalf("chat seam called %d times with distillation off, want 0", calls)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "skills")); !os.IsNotExist(err) {
		t.Fatalf("no skills dir should be created when off, stat err = %v", err)
	}
}

// TestSkillDistillationOn_ApproverDenyQuarantinesNotActive wires the
// production approver (AskUserFn answering "n") into a real
// SessionLifecycle and proves a complex successful session ends with a
// quarantined draft, never an active skill.
func TestSkillDistillationOn_ApproverDenyQuarantinesNotActive(t *testing.T) {
	t.Setenv("REFLECT_SKILL_DISTILLATION", "")
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	calls := 0
	sess := engine.NewSession("test", "test-model", "system", nil)
	sess.SetAskUserFn(func(string) (string, error) { return "n", nil })
	store := skillDistillationStore(sess, skillDistillationSettings(true), skillApprovalFromAskUser(sess), fakeSkillDistillerChat(&calls))
	if store == nil {
		t.Fatal("enabled skill distillation must construct a store")
	}
	lc := &lifecycle.SessionLifecycle{SkillStore: store}
	err := lc.OnSessionEnd(context.Background(), struct{}{}, complexAuthOutcome())
	if err == nil || !strings.Contains(err.Error(), "draft:") {
		t.Fatalf("OnSessionEnd err = %v, want quarantined-draft distill error", err)
	}
	if calls != 1 {
		t.Fatalf("chat calls = %d, want exactly 1 bounded distillation call", calls)
	}
	assertSkillNotActiveQuarantined(t, stateDir)
}

// TestSkillDistillationOn_ApproverAllowActivates proves the interactive
// "y" path activates the distilled skill through the same production
// wiring (AskUserFn approver + gated adapter + isComplex firing).
func TestSkillDistillationOn_ApproverAllowActivates(t *testing.T) {
	t.Setenv("REFLECT_SKILL_DISTILLATION", "")
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	calls := 0
	sess := engine.NewSession("test", "test-model", "system", nil)
	sess.SetAskUserFn(func(question string) (string, error) {
		if !strings.Contains(question, "auth-refactor") {
			t.Errorf("approval question should name the skill, got %q", question)
		}
		return "y", nil
	})
	store := skillDistillationStore(sess, skillDistillationSettings(true), skillApprovalFromAskUser(sess), fakeSkillDistillerChat(&calls))
	if store == nil {
		t.Fatal("enabled skill distillation must construct a store")
	}
	lc := &lifecycle.SessionLifecycle{SkillStore: store}
	if err := lc.OnSessionEnd(context.Background(), struct{}{}, complexAuthOutcome()); err != nil {
		t.Fatalf("OnSessionEnd: %v", err)
	}
	active := filepath.Join(stateDir, "skills", "auth-refactor", "SKILL.md")
	data, err := os.ReadFile(active)
	if err != nil {
		t.Fatalf("approved distilled skill must be active: %v", err)
	}
	if !strings.Contains(string(data), "## Workflow") {
		t.Fatalf("distilled SKILL.md missing workflow:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "skills", ".quarantine", "auth-refactor", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("approved skill must not be quarantined, stat err = %v", err)
	}
}

// TestSkillDistillationOn_NoApproverQuarantines is the headless rule:
// enabled, but the session has no interactive AskUserFn (batch /
// daemon / ACP), so the production approver denies by default and the
// draft quarantines — it is never auto-activated.
func TestSkillDistillationOn_NoApproverQuarantines(t *testing.T) {
	t.Setenv("REFLECT_SKILL_DISTILLATION", "")
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	calls := 0
	sess := engine.NewSession("test", "test-model", "system", nil)
	// Deliberately no SetAskUserFn: headless.
	store := skillDistillationStore(sess, skillDistillationSettings(true), skillApprovalFromAskUser(sess), fakeSkillDistillerChat(&calls))
	if store == nil {
		t.Fatal("enabled skill distillation must construct a store")
	}
	lc := &lifecycle.SessionLifecycle{SkillStore: store}
	err := lc.OnSessionEnd(context.Background(), struct{}{}, complexAuthOutcome())
	if err == nil {
		t.Fatal("headless distillation must report the quarantined draft, not succeed silently")
	}
	assertSkillNotActiveQuarantined(t, stateDir)
}

// TestSkillDistillationOn_SimpleSessionDoesNotFire proves the cost
// bound survives production wiring: a successful but non-complex
// outcome (files+tools < complexityThreshold) pays no LLM call.
func TestSkillDistillationOn_SimpleSessionDoesNotFire(t *testing.T) {
	t.Setenv("REFLECT_SKILL_DISTILLATION", "")
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	calls := 0
	sess := engine.NewSession("test", "test-model", "system", nil)
	sess.SetAskUserFn(func(string) (string, error) { return "y", nil })
	store := skillDistillationStore(sess, skillDistillationSettings(true), skillApprovalFromAskUser(sess), fakeSkillDistillerChat(&calls))
	lc := &lifecycle.SessionLifecycle{SkillStore: store}
	simple := lifecycle.SessionOutcome{
		Success:   true,
		TaskGoal:  "Refactor the auth module",
		ToolsUsed: []string{"Read"},
	}
	if err := lc.OnSessionEnd(context.Background(), struct{}{}, simple); err != nil {
		t.Fatalf("OnSessionEnd simple: %v", err)
	}
	if calls != 0 {
		t.Fatalf("non-complex session made %d chat calls, want 0 (isComplex gate)", calls)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "skills", "auth-refactor", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("non-complex session must not distill a skill, stat err = %v", err)
	}
}
