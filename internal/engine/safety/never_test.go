package safety

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/governance"
)

func TestNeverAllow_BlocksEvenAtYOLO(t *testing.T) {
	pe := NewPermissionEngine()
	pe.SetNeverAllow([]string{"Write(*.env)", "Bash(rm -rf *)"})
	pe.Autonomy = AutonomyYOLO

	// Write(*.env) should be blocked even at YOLO.
	d := pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Write", Args: map[string]interface{}{"path": ".env"}})
	if d.Outcome != DecisionDeny {
		t.Fatalf("Write(*.env) should be denied at YOLO, got %#v", d)
	}

	// Bash(rm -rf *) should be blocked (also blocked by destructive hard-deny,
	// but never-rule fires first).
	d = pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "rm -rf /tmp"}})
	if d.Outcome != DecisionDeny {
		t.Fatalf("Bash(rm -rf *) should be denied, got %#v", d)
	}

	// A safe Write should still be allowed at YOLO.
	d = pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Write", Args: map[string]interface{}{"path": "main.go"}})
	if d.Outcome != DecisionAllow {
		t.Fatalf("Write(main.go) should be allowed at YOLO, got %#v", d)
	}
}

// The help and the user guide write "with any arguments" as ":*".
func TestNeverAllow_DocumentedPrefixForm(t *testing.T) {
	pe := NewPermissionEngine()
	pe.SetNeverAllow([]string{"Bash(git push:*)"})
	pe.Autonomy = AutonomyYOLO

	for command, want := range map[string]DecisionOutcome{
		"git push":             DecisionDeny,
		"git push origin main": DecisionDeny,
		"git status":           DecisionAllow,
	} {
		d := pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": command}})
		if d.Outcome != want {
			t.Errorf("%s: %v (%v), want %v", command, d.Outcome, d.Reason, want)
		}
	}
}

func TestNeverAllow_BlockedByBypass(t *testing.T) {
	// Even with bypass enabled, never-rules must win.
	pe := NewPermissionEngine()
	pe.SetNeverAllow([]string{"Delete"})
	pe.Autonomy = AutonomyYOLO
	if !pe.BypassKill.EnableScoped(nil, time.Time{}, "never-rule test") {
		t.Fatal("failed to enable test bypass")
	}

	d := pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Delete"})
	if d.Outcome != DecisionDeny {
		t.Fatalf("Delete should be denied even with bypass, got %#v", d)
	}
}

func TestNeverAllow_BlocksSpecStageWorkflowAllow(t *testing.T) {
	pe := NewPermissionEngine()
	pe.Stage = SpecStagePlan
	pe.SetNeverAllow([]string{"Read(*)"})

	d := pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Read", Args: map[string]interface{}{"path": "README.md"}})
	if d.Outcome != DecisionDeny || d.Reason != ReasonRuleDenied {
		t.Fatalf("never-rule during spec stage = %#v, want rule denial", d)
	}
}

func TestNeverAllow_WildcardTool(t *testing.T) {
	pe := NewPermissionEngine()
	pe.SetNeverAllow([]string{"*.env"}) // tool-wide wildcard via "*:*.env" syntax
	// parseRuleSpec("*.env") → tool="*.env", pattern="" → treated as tool match.
	// Use the explicit form instead.
	pe.SetNeverAllow([]string{"Write(*.env)", "Edit(*.env)"})
	pe.Autonomy = AutonomyFull

	d := pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Edit", Args: map[string]interface{}{"path": "config.env"}})
	if d.Outcome != DecisionDeny {
		t.Fatalf("Edit(*.env) should be denied, got %#v", d)
	}
}

func TestNeverAllow_SetAndClear(t *testing.T) {
	pe := NewPermissionEngine()
	pe.SetNeverAllow([]string{"Write(*.env)"})
	if len(pe.NeverAllow()) != 1 {
		t.Fatal("expected 1 never rule")
	}
	pe.SetNeverAllow(nil)
	if len(pe.NeverAllow()) != 0 {
		t.Fatal("expected 0 never rules after clear")
	}
}

// A ceiling has to hold for every command of a shell line, not only for a line
// that starts with the forbidden one.
func TestHardCeilingsHoldInsideAShellLine(t *testing.T) {
	open := govPolicy(governance.Capability{Scope: "bash", Action: governance.ActionDeny, Pattern: "git push*"})
	open.FailClosed = false
	closed := govPolicy(governance.Capability{Scope: "bash", Action: governance.ActionAllow, Pattern: "go test*"})
	padding := strings.Repeat("a", 130)

	tests := []struct {
		name    string
		never   []string
		policy  *governance.Layer
		command string
		want    DecisionReason
	}{
		{"never rule", []string{"Bash(git push *)"}, nil, "cd app && git push origin main", ReasonRuleDenied},
		{"never rule behind the display limit", []string{"Bash(*push*)"}, nil, "echo " + padding + "; git push origin main", ReasonRuleDenied},
		{"policy deny", nil, open, "cd app && git push origin main", ReasonGovernance},
		{"policy allow list", nil, closed, "go test ./...; make deploy", ReasonGovernance},
		{"policy allow list with a filter", nil, closed, "go test ./... 2>&1 | tail -5", ReasonAutonomy},
		{"unrelated command", []string{"Bash(git push *)"}, open, "cd app && git pull", ReasonAutonomy},
	}
	for _, tt := range tests {
		pe := NewPermissionEngine()
		pe.Autonomy = AutonomyYOLO
		pe.SetNeverAllow(tt.never)
		pe.Governance = governance.New()
		pe.Governance.SetPolicy(tt.policy)
		d := pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": tt.command}})
		if d.Reason != tt.want {
			t.Errorf("%s: %q = %s (%s), want %s", tt.name, tt.command, d.Outcome, d.Reason, tt.want)
		}
	}
}

func TestDangerousExemptionCoversOnlyItsCommand(t *testing.T) {
	pe := NewPermissionEngine()
	pe.ClassifierAllowDangerous = []string{"Bash(git push --force*)"}
	if !pe.classifierDangerousAllowed("Bash", "git push --force origin topic") {
		t.Error("configured command is not exempt")
	}
	if pe.classifierDangerousAllowed("Bash", "git push --force origin topic; rm -rf src") {
		t.Error("exemption for one command also covered the next one")
	}
}
