package cmd

import (
	"context"
	"fmt"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
)

// powerLevels are the levels 1 to 10 of /power: which of the
// models that the current model's maker has at this provider (0 is the cheapest,
// 1 the middle one, 2 the dearest), how many steps a request may take, and how
// much more the session may cost.
var powerLevels = [...]struct {
	model, turns int
	budgetUSD    float64
}{
	{0, 5, 0.05},
	{0, 10, 0.05},
	{1, 15, 0.10},
	{1, 20, 0.20},
	{1, 30, 0.50},
	{1, 40, 0.50},
	{1, 50, 0.50},
	{2, 60, 1.00},
	{2, 80, 2.00},
	{2, 100, 5.00},
}

// applyPower sets a session to a power level and tells what that means.
func applyPower(sess *engine.Session, level int) (string, error) {
	if level < 1 || level > len(powerLevels) {
		return "", fmt.Errorf("the power level must be between 1 and %d", len(powerLevels))
	}
	power := powerLevels[level-1]
	if siblings := gateway.SiblingModels(context.Background(), sess.Provider(), sess.Model()); len(siblings) > 0 {
		sess.SetModel(siblings[power.model*(len(siblings)-1)/2].Name)
	}
	if err := sess.SetMaxTurns(power.turns); err != nil {
		return "", err
	}
	if err := sess.SetMaxBudgetUSD(sess.CostValue().Total() + power.budgetUSD); err != nil {
		return "", err
	}
	return fmt.Sprintf("Power %d: %s, up to %d steps for a request, up to $%.2f more for this session.", level, sess.Model(), power.turns, power.budgetUSD), nil
}
