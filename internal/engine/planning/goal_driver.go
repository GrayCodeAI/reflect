package planning

import (
	"fmt"
	"strings"
	"sync"
)

// GoalDriverState tracks automatic continuation rounds for a GoalTracker goal.
// Ported from DeepSeek-Harness @deepseek-ai/dsh-goal-round-driver.
type GoalDriverState struct {
	GoalID       string `json:"goal_id"`
	Objective    string `json:"objective"`
	Revision     int    `json:"revision"`
	Round        int    `json:"round"`
	MaxRounds    int    `json:"max_rounds"`
	Armed        bool   `json:"armed"`
	CompeteFence bool   `json:"compete_fence,omitempty"`
}

// GoalRoundDriver coordinates bounded same-session goal continuation rounds
// with user-interjection fences and revision checks.
type GoalRoundDriver struct {
	mu    sync.Mutex
	state GoalDriverState
}

// NewGoalRoundDriver creates an unarmed driver.
func NewGoalRoundDriver() *GoalRoundDriver {
	return &GoalRoundDriver{}
}

// Arm enables automatic round driving for an active objective up to maxRounds.
func (d *GoalRoundDriver) Arm(goalID, objective string, maxRounds int) {
	if maxRounds <= 0 {
		maxRounds = 8
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state = GoalDriverState{
		GoalID:    strings.TrimSpace(goalID),
		Objective: strings.TrimSpace(objective),
		Revision:  d.state.Revision + 1,
		Round:     0,
		MaxRounds: maxRounds,
		Armed:     true,
	}
}

// Disarm stops automatic rounds cleanly (e.g., on goal completion or user stop).
func (d *GoalRoundDriver) Disarm() {
	d.mu.Lock()
	d.state.Armed = false
	d.mu.Unlock()
}

// NotifyUserInterjection trips the competing-input race fence and disarms the
// pending automatic round so explicit human input always takes priority.
func (d *GoalRoundDriver) NotifyUserInterjection() {
	d.mu.Lock()
	d.state.CompeteFence = true
	d.state.Armed = false
	d.mu.Unlock()
}

// NextRoundPrompt validates GoalTracker state + driver fences and returns the
// `<goal_round>` continuation prompt if another round is permitted.
func (d *GoalRoundDriver) NextRoundPrompt(gt *GoalTracker) (prompt string, round int, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if !d.state.Armed || d.state.CompeteFence {
		return "", 0, false
	}
	if d.state.Round >= d.state.MaxRounds {
		d.state.Armed = false
		return "", 0, false
	}
	if gt != nil {
		gt.mu.RLock()
		active := gt.ActiveGoal
		if active == nil && d.state.GoalID != "" {
			active = gt.Goals[d.state.GoalID]
		}
		var status GoalStatus
		var id, desc string
		if active != nil {
			status = active.Status
			id = active.ID
			desc = active.Description
		}
		gt.mu.RUnlock()
		if active == nil {
			d.state.Armed = false
			return "", 0, false
		}
		if d.state.GoalID != "" && id != d.state.GoalID {
			d.state.Armed = false
			return "", 0, false
		}
		if status == GoalCompleted || status == GoalFailed || status == GoalBlocked {
			d.state.Armed = false
			return "", 0, false
		}
		if strings.TrimSpace(desc) != "" {
			d.state.Objective = desc
		}
	}

	d.state.Round++
	prompt = fmt.Sprintf(
		"<goal_round>\nObjective: %q\nRound: %d/%d\n\n"+
			"Continue working toward the objective in this same session. Treat the current workspace, "+
			"tool results, and durable session state as authoritative; inspect them instead of assuming "+
			"earlier narration is still current. Make concrete progress and verify the result. Before "+
			"claiming completion, gather evidence that the whole objective is achieved and mark the goal complete. "+
			"If work remains, leave the goal active for the next round.\n</goal_round>",
		d.state.Objective, d.state.Round, d.state.MaxRounds,
	)
	return prompt, d.state.Round, true
}

// State returns a snapshot of the driver's round state.
func (d *GoalRoundDriver) State() GoalDriverState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state
}
