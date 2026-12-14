package planning

import (
	"strings"
	"testing"
)

func TestGoalRoundDriver_ContinuationAndFences(t *testing.T) {
	gt := NewGoalTracker()
	g := gt.AddGoal("Achieve 100% test pass")
	_ = gt.StartGoal(g.ID)

	drv := NewGoalRoundDriver()
	drv.Arm(g.ID, g.Description, 2)

	p1, r1, ok := drv.NextRoundPrompt(gt)
	if !ok || r1 != 1 || !strings.Contains(p1, "Round: 1/2") {
		t.Fatalf("unexpected round 1: ok=%v r=%d p=%q", ok, r1, p1)
	}
	p2, r2, ok := drv.NextRoundPrompt(gt)
	if !ok || r2 != 2 || !strings.Contains(p2, "Round: 2/2") {
		t.Fatalf("unexpected round 2: ok=%v r=%d p=%q", ok, r2, p2)
	}
	// Budget exhausted on round 3
	if _, _, ok := drv.NextRoundPrompt(gt); ok {
		t.Fatal("expected round 3 to stop at MaxRounds=2")
	}

	// Goal completion stops driving immediately
	drv.Arm(g.ID, g.Description, 5)
	_ = gt.CompleteGoal(g.ID)
	if _, _, ok := drv.NextRoundPrompt(gt); ok {
		t.Fatal("expected completed goal to stop GoalRoundDriver")
	}

	// User interjection fence disarms active driving
	g2 := gt.AddGoal("Second goal")
	_ = gt.StartGoal(g2.ID)
	drv.Arm(g2.ID, g2.Description, 5)
	drv.NotifyUserInterjection()
	if _, _, ok := drv.NextRoundPrompt(gt); ok {
		t.Fatal("expected NotifyUserInterjection fence to disarm driver")
	}
}
