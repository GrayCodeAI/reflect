package safety

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/permissions/stableid"
)

// TestGoldenDecisionTable_TierToolClassifier is the golden decision table
// for the collapsed three modes: tier × tool × classifier outcome via the
// non-prompting evaluator (Ask = would prompt the user). Columns are
// Manual, Semi-auto, YOLO.
func TestGoldenDecisionTable_TierToolClassifier(t *testing.T) {
	modes := []AutonomyLevel{AutonomyManual, AutonomySemiAuto, AutonomyYOLO}
	cases := []struct {
		name string
		args map[string]interface{}
		want [3]DecisionOutcome
	}{
		{"Read", map[string]interface{}{"path": "main.go"}, [3]DecisionOutcome{DecisionAsk, DecisionAllow, DecisionAllow}},
		{"Write", map[string]interface{}{"path": "main.go"}, [3]DecisionOutcome{DecisionAsk, DecisionAllow, DecisionAllow}},              // safe write (classifier)
		{"Write", map[string]interface{}{"path": ".env"}, [3]DecisionOutcome{DecisionAsk, DecisionAsk, DecisionAllow}},                   // unsafe write (classifier)
		{"Bash", map[string]interface{}{"command": "git status"}, [3]DecisionOutcome{DecisionAsk, DecisionAllow, DecisionAllow}},         // safe shell (classifier)
		{"Bash", map[string]interface{}{"command": "python -c 'print(1)'"}, [3]DecisionOutcome{DecisionAsk, DecisionAsk, DecisionAllow}}, // unsafe shell (classifier)
		{"WebFetch", map[string]interface{}{"url": "https://example.com"}, [3]DecisionOutcome{DecisionAsk, DecisionAllow, DecisionAllow}},
		{"Download", map[string]interface{}{"destination": "data/x.json"}, [3]DecisionOutcome{DecisionAsk, DecisionAllow, DecisionAllow}},
		{"Download", map[string]interface{}{"destination": ".git/config"}, [3]DecisionOutcome{DecisionAsk, DecisionAsk, DecisionAllow}}, // unsafe write
		{"Screenshot", map[string]interface{}{"path": "../shot.png"}, [3]DecisionOutcome{DecisionAsk, DecisionAsk, DecisionAllow}},
		{"Browser", map[string]interface{}{"action": "content"}, [3]DecisionOutcome{DecisionAsk, DecisionAllow, DecisionAllow}},
	}
	for _, c := range cases {
		for i, mode := range modes {
			pe := NewPermissionEngine()
			pe.Autonomy = mode
			pe.Profile = ProfileFromLevel(mode)
			got := pe.EvaluateTool(context.Background(), ToolCallInfo{Name: c.name, Args: c.args})
			if got.Outcome != c.want[i] {
				t.Errorf("mode=%s tool=%s args=%v: outcome=%s (%s), want %s", mode, c.name, c.args, got.Outcome, got.Reason, c.want[i])
			}
		}
	}
}

// TestGoldenDecisionTable_DestructiveHardFloorEveryMode verifies the hard
// floor survives every mode, including YOLO.
func TestGoldenDecisionTable_DestructiveHardFloorEveryMode(t *testing.T) {
	for _, mode := range AllAutonomyLevels() {
		pe := NewPermissionEngine()
		pe.Autonomy = mode
		d := pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "rm -rf /"}})
		if d.Outcome != DecisionDeny {
			t.Errorf("mode %s: destructive command outcome=%s, want deny", mode, d.Outcome)
		}
		// Never-allow also survives every mode.
		pe.SetNeverAllow([]string{"Write(*.env)"})
		d = pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Write", Args: map[string]interface{}{"path": ".env"}})
		if d.Outcome != DecisionDeny {
			t.Errorf("mode %s: never-allow outcome=%s, want deny", mode, d.Outcome)
		}
	}
}

// TestRuleStoreMigration_LegacyStoresFrozenIntoPrimary verifies the
// read-once migration: grants written to the legacy Memory store before
// and after migration (via the write-through mirror) are decided from the
// primary store, and repeated migration is idempotent.
func TestRuleStoreMigration_LegacyStoresFrozenIntoPrimary(t *testing.T) {
	// Struct-literal engine: no primary store yet, legacy stores populated
	// before first use (the pre-collapse construction pattern).
	mem := NewPermissionMemory()
	mem.AlwaysDeny("Write")
	mem.AllowSpec("Bash(git:*)")
	pe := &PermissionEngine{
		Memory:        mem,
		Classifier:    permissions.NewClassifier(),
		BypassKill:    permissions.NewBypassKillswitch(),
		Autonomy:      AutonomyManual,
		UnifiedGrants: permissions.NewUnifiedGrants(mem),
		Profile:       ProfileFromLevel(AutonomyManual),
	}
	// Struct-literal engines migrate at their wiring boundary (as
	// NewPermissionEngine does); the lazy ensure in the decision path is
	// only a safety net for direct CheckToolDecision callers.
	pe.MigrateLegacyRules()

	d := pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Write", Args: map[string]interface{}{"path": "x.go"}})
	if d.Outcome != DecisionDeny {
		t.Fatalf("migrated Memory deny: outcome=%s, want deny", d.Outcome)
	}
	d = pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "git status"}})
	if d.Outcome != DecisionAllow {
		t.Fatalf("migrated Memory allow: outcome=%s reason=%s, want allow", d.Outcome, d.Reason)
	}

	// Post-migration Memory mutation flows through the mirror.
	mem.AlwaysAllowExact("Bash", "echo migrated")
	d = pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "echo migrated"}})
	if d.Outcome != DecisionAllow {
		t.Fatalf("post-migration mirrored allow: outcome=%s, want allow", d.Outcome)
	}

	// Re-running migration must not duplicate rules.
	before := len(pe.Rules.Rules())
	pe.MigrateLegacyRules()
	pe.MigrateLegacyRules()
	if after := len(pe.Rules.Rules()); after != before {
		t.Fatalf("migration not idempotent: rule count %d -> %d", before, after)
	}

	// Resetting session memory removes its mirrored rules but keeps the
	// engine functional.
	mem.Reset()
	d = pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Write", Args: map[string]interface{}{"path": "x.go"}})
	if d.Outcome != DecisionAsk { // Manual asks again; deny is gone
		t.Fatalf("after Memory.Reset: outcome=%s, want ask at Manual", d.Outcome)
	}
}

// TestRuleStoreMigration_PersistedExactRules verifies persisted stable-id
// exact rules assigned after construction are migrated into the primary
// store and decided from there.
func TestRuleStoreMigration_PersistedExactRules(t *testing.T) {
	store := permissions.NewStableRuleStore(filepath.Join(t.TempDir(), "stable-rules.json"))
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Remember(stableid.KindCommand, "command\x00git status", "git status", stableid.Allow); !ok {
		t.Fatal("remember allow")
	}
	if _, ok := store.Remember(stableid.KindCommand, "command\x00git push", "git push", stableid.Deny); !ok {
		t.Fatal("remember deny")
	}

	pe := NewPermissionEngine() // already migrated at construction (no exact store yet)
	pe.Autonomy = AutonomyManual
	pe.ExactRules = store

	d := pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "git status"}})
	if d.Outcome != DecisionAllow {
		t.Fatalf("migrated exact allow: outcome=%s reason=%s, want allow", d.Outcome, d.Reason)
	}
	d = pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "git push"}})
	if d.Outcome != DecisionDeny {
		t.Fatalf("migrated exact deny: outcome=%s, want deny", d.Outcome)
	}
	// Exactness preserved: a different command is not granted by the rule.
	d = pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "git commit -am change"}})
	if d.Reason == ReasonGrantAllowed {
		t.Fatalf("exact rule leaked to different command: %+v", d)
	}

	// Revoke via re-sync removes the migrated rule.
	var denyID uint64
	for _, r := range store.List() {
		if r.Decision == stableid.Deny {
			denyID = r.ID
		}
	}
	if denyID == 0 || !store.Revoke(denyID) {
		t.Fatal("revoke deny rule")
	}
	pe.MigrateLegacyRules()
	d = pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "git push"}})
	if d.Outcome == DecisionDeny && d.Reason == ReasonGrantDenied {
		t.Fatalf("revoked exact deny still consulted: %+v", d)
	}
}

// TestSingleConsultedStore_GrepProof is the grep proof required by P0-1:
// the decision-path functions consult only the primary Rules store. The
// legacy stores appear only in the migration boundary
// (ensurePrimaryRuleStore / MigrateLegacyRules), never in the lookup or
// the core evaluator.
func TestSingleConsultedStore_GrepProof(t *testing.T) {
	src, err := os.ReadFile("permission_engine.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	section := func(start, end string) string {
		i := strings.Index(text, start)
		if i < 0 {
			t.Fatalf("section start %q not found", start)
		}
		j := strings.Index(text[i:], end)
		if j < 0 {
			t.Fatalf("section end %q not found after %q", end, start)
		}
		return text[i : i+j]
	}

	lookup := section("// lookupRememberedRule consults", "// SetNeverAllow")
	if !strings.Contains(lookup, "pe.Rules.Check") {
		t.Fatal("lookupRememberedRule must consult pe.Rules.Check")
	}
	for _, forbidden := range []string{"UnifiedGrants.Check", "pe.Memory.Check", "ExactRules.Resolve", "pe.Memory.Grants", "UnifiedGrants.All", ".CheckWithIdentity"} {
		if strings.Contains(lookup, forbidden) {
			t.Fatalf("lookupRememberedRule still consults legacy store via %q", forbidden)
		}
	}

	eval := section("func (pe *PermissionEngine) evaluateToolDecision", "func (pe *PermissionEngine) isUntrustedTool")
	for _, forbidden := range []string{"pe.ExactRules", "ExactRules.Resolve", "UnifiedGrants.Check", "pe.Memory.Check"} {
		if strings.Contains(eval, forbidden) {
			t.Fatalf("evaluateToolDecision still consults legacy store via %q", forbidden)
		}
	}
	if !strings.Contains(eval, "lookupRememberedRule") {
		t.Fatal("evaluateToolDecision should delegate rule lookup to lookupRememberedRule")
	}
	if !strings.Contains(eval, "workflowGuard().Evaluate") {
		t.Fatal("evaluateToolDecision should invoke the workflow-layer guard")
	}
}

// TestLegacyTierValuesNormalizeInEngine verifies retired numeric tiers set
// directly on the engine collapse stricter-or-equal.
func TestLegacyTierValuesNormalizeInEngine(t *testing.T) {
	pe := NewPermissionEngine()
	pe.Autonomy = AutonomyLevel(3) // retired Full
	d := pe.EvaluateTool(context.Background(), ToolCallInfo{Name: "Write", Args: map[string]interface{}{"path": ".env"}})
	if d.Outcome != DecisionAsk {
		t.Fatalf("legacy Full (3) on unsafe write: outcome=%s, want ask (Semi-auto)", d.Outcome)
	}
	// Direct (non-clone) evaluation normalizes the engine's own level.
	_ = pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Write", Args: map[string]interface{}{"path": ".env"}})
	if pe.Autonomy != AutonomySemiAuto {
		t.Fatalf("engine autonomy after evaluation = %d, want Semi-auto", pe.Autonomy)
	}

	pe2 := NewPermissionEngine()
	pe2.Autonomy = AutonomyLevel(1) // retired Basic
	d = pe2.EvaluateTool(context.Background(), ToolCallInfo{Name: "Read", Args: map[string]interface{}{"path": "x.go"}})
	if d.Outcome != DecisionAsk {
		t.Fatalf("legacy Basic (1) on read: outcome=%s, want ask (Manual)", d.Outcome)
	}
}
