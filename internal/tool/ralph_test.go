package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRalphTool_FreshRoundsAndBudgetLimit(t *testing.T) {
	rounds := 0
	ctx := WithToolContext(context.Background(), &ToolContext{
		RalphRoundFn: func(_ context.Context, obj string, prev *RalphRoundReport, round, maxRounds int) (RalphRoundReport, error) {
			rounds++
			if round == 1 {
				if prev != nil {
					t.Fatal("round 1 should have nil prev handoff")
				}
				return RalphRoundReport{
					Status:    RalphContinue,
					Summary:   "Inspected repo",
					Evidence:  []string{"read main.go"},
					NextSteps: []string{"add tests"},
				}, nil
			}
			if prev == nil || prev.Summary != "Inspected repo" {
				t.Fatalf("round 2 missing previous handoff: %+v", prev)
			}
			return RalphRoundReport{
				Status:   RalphComplete,
				Summary:  "All fixed",
				Evidence: []string{"go test passed"},
			}, nil
		},
	})
	raw, _ := json.Marshal(map[string]any{"objective": "Fix build", "max_rounds": 5})
	out, err := (RalphTool{}).Execute(ctx, raw)
	if err != nil {
		t.Fatalf("RalphTool failed: %v", err)
	}
	if rounds != 2 || !strings.Contains(out, `"status": "complete"`) {
		t.Fatalf("unexpected Ralph result (rounds=%d): %q", rounds, out)
	}

	// Budget-limited termination when continue repeats to max_rounds.
	budgetCtx := WithToolContext(context.Background(), &ToolContext{
		RalphRoundFn: func(context.Context, string, *RalphRoundReport, int, int) (RalphRoundReport, error) {
			return RalphRoundReport{
				Status:    RalphContinue,
				Summary:   "Still working",
				NextSteps: []string{"keep going"},
			}, nil
		},
	})
	rawBudget, _ := json.Marshal(map[string]any{"objective": "Converge", "max_rounds": 2})
	out, err = (RalphTool{}).Execute(budgetCtx, rawBudget)
	if err != nil || !strings.Contains(out, `"status": "budget-limited"`) {
		t.Fatalf("expected budget-limited status, got err=%v out=%q", err, out)
	}
}

func TestValidateRalphReport_Contracts(t *testing.T) {
	if err := ValidateRalphReport(RalphRoundReport{Status: RalphComplete, Summary: "done"}); err == nil {
		t.Fatal("complete report without evidence should fail")
	}
	if err := ValidateRalphReport(RalphRoundReport{Status: RalphContinue, Summary: "mid"}); err == nil {
		t.Fatal("continue report without next_steps should fail")
	}
	if err := ValidateRalphReport(RalphRoundReport{Status: RalphBlocked, Summary: "stuck"}); err == nil {
		t.Fatal("blocked report without blocker should fail")
	}
}
