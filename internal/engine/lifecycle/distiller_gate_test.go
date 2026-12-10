package lifecycle

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/intelligence/memory"
	"github.com/GrayCodeAI/reflect/internal/plugin"
)

func fakeDistillerChat(prompt string) (string, error) {
	if !strings.Contains(prompt, "Refactor the auth module") {
		return "", errors.New("unexpected prompt: " + prompt)
	}
	return `{"name":"Auth Refactor","description":"Refactors auth modules safely","steps":["Read auth code","Edit middleware"],"tools":["Read","Edit"],"patterns":["table tests"]}`, nil
}

func TestSkillDistillerAdapter_DenyQuarantinesNotActive(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	stored := false
	adapter := &SkillDistillerAdapter{
		SD:   &memory.SkillDistiller{},
		Chat: fakeDistillerChat,
		Approve: func(plugin.SkillApprovalRequest) (bool, error) {
			return false, nil
		},
		Store: func(*memory.DistilledSkill) error { stored = true; return nil },
	}
	err := adapter.Distill("Refactor the auth module", []string{"Read", "Edit", "Bash"}, "success")
	if err == nil || !strings.Contains(err.Error(), "draft:") {
		t.Fatalf("Distill deny err = %v, want quarantined draft error", err)
	}
	if stored {
		t.Fatal("Store must not run for a denied skill")
	}
	active := filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "skills", "auth-refactor", "SKILL.md")
	if _, err := os.Stat(active); !os.IsNotExist(err) {
		t.Fatalf("denied distilled skill must not be active, stat err = %v", err)
	}
	draft := filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "skills", ".quarantine", "auth-refactor", "SKILL.md")
	if _, err := os.Stat(draft); err != nil {
		t.Fatalf("quarantine draft missing: %v", err)
	}
}

func TestSkillDistillerAdapter_ApproveActivates(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	stored := false
	adapter := &SkillDistillerAdapter{
		SD:   &memory.SkillDistiller{},
		Chat: fakeDistillerChat,
		Approve: func(req plugin.SkillApprovalRequest) (bool, error) {
			if req.Source != "distiller" {
				t.Errorf("source = %q, want distiller", req.Source)
			}
			return true, nil
		},
		Store: func(*memory.DistilledSkill) error { stored = true; return nil },
	}
	if err := adapter.Distill("Refactor the auth module", []string{"Read", "Edit", "Bash"}, "success"); err != nil {
		t.Fatalf("Distill approve: %v", err)
	}
	if !stored {
		t.Fatal("Store should run after gated activation")
	}
	active := filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "skills", "auth-refactor", "SKILL.md")
	data, err := os.ReadFile(active)
	if err != nil {
		t.Fatalf("active distilled skill missing: %v", err)
	}
	if !strings.Contains(string(data), "## Workflow") {
		t.Fatalf("distilled SKILL.md missing workflow:\n%s", data)
	}
}

func TestSkillDistillerAdapter_NoApproverFailsClosed(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	adapter := &SkillDistillerAdapter{SD: &memory.SkillDistiller{}, Chat: fakeDistillerChat}
	err := adapter.Distill("Refactor the auth module", []string{"Read"}, "success")
	if err == nil || !strings.Contains(err.Error(), "no approver") {
		t.Fatalf("err = %v, want fail-closed no-approver error", err)
	}
}

// TestOnSessionEnd_DistillerFiresOnComplexFixture proves the
// lifecycle threshold path (isComplex: files+tools >= 3, success)
// reaches the gated adapter on a fixture outcome.
func TestOnSessionEnd_DistillerFiresOnComplexFixture(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	adapter := &SkillDistillerAdapter{
		SD:      &memory.SkillDistiller{},
		Chat:    fakeDistillerChat,
		Approve: func(plugin.SkillApprovalRequest) (bool, error) { return true, nil },
	}
	lc := &SessionLifecycle{SkillStore: adapter}
	outcome := SessionOutcome{
		Success:      true,
		TaskGoal:     "Refactor the auth module",
		FilesChanged: []string{"auth.go", "middleware.go"},
		ToolsUsed:    []string{"Read", "Edit"},
	}
	if err := lc.OnSessionEnd(nil, struct{}{}, outcome); err != nil {
		t.Fatalf("OnSessionEnd: %v", err)
	}
	active := filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "skills", "auth-refactor", "SKILL.md")
	if _, err := os.Stat(active); err != nil {
		t.Fatalf("complex fixture should distill an active skill: %v", err)
	}
}
