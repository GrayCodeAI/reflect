package cmd

import (
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestPowerKeepsProviderAndMaker(t *testing.T) {
	for _, c := range []struct{ provider, model, low, high string }{
		{"openai", "gpt-4o", "gpt-4o-mini", "gpt-4o"},
		{"anthropic", "claude-sonnet-4-6", "claude-haiku-4-5-20251001", "claude-opus-4-6"},
		{"openrouter", "anthropic/claude-sonnet-4-6", "anthropic/claude-sonnet-4-6", "anthropic/claude-sonnet-4-6"},
		{"my_box", "own-model", "own-model", "own-model"},
	} {
		sess := engine.NewSession(c.provider, c.model, "", tool.NewRegistry())
		sess.CostValue().TotalCostUSD = 3
		for _, step := range []struct {
			level int
			model string
		}{{1, c.low}, {10, c.high}, {2, c.low}} {
			told, err := applyPower(sess, step.level)
			if err != nil || sess.Model() != step.model || sess.Provider() != c.provider || !strings.Contains(told, step.model) {
				t.Errorf("level %d in a session with %s of %s: %s of %s, %q, %v", step.level, c.model, c.provider, sess.Model(), sess.Provider(), told, err)
			}
			// What the session has cost before must not end it at once.
			power, limits := powerLevels[step.level-1], sess.LifecycleSvc().Limits()
			if limits.MaxBudgetUSD() != 3+power.budgetUSD || limits.MaxTurns() != power.turns {
				t.Errorf("level %d allows $%.2f and %d steps", step.level, limits.MaxBudgetUSD(), limits.MaxTurns())
			}
		}
	}
	sess := engine.NewSession("openai", "gpt-4o", "", tool.NewRegistry())
	for _, level := range []int{-1, 0, 11} {
		if _, err := applyPower(sess, level); err == nil || sess.Model() != "gpt-4o" {
			t.Errorf("level %d was taken", level)
		}
	}
}
