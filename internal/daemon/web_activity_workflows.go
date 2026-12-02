package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

// Workflow activity is an allowlisted projection. Configuration, command
// arguments, tool output and definition prompts are never sent by this route.
type activityWorkflow struct {
	Seq       uint64                  `json:"seq"`
	Turn      int                     `json:"turn,omitempty"`
	StartedAt *time.Time              `json:"started_at,omitempty"`
	Status    string                  `json:"status"`
	Steps     []*activityWorkflowStep `json:"steps"`
}

type activityWorkflowStep struct {
	Name       string           `json:"name"`
	Status     string           `json:"status"`
	Workflow   string           `json:"workflow,omitempty"`
	Definition []definitionStep `json:"definition,omitempty"`
}

type definitionStep struct {
	Name string `json:"name"`
	Tool string `json:"tool,omitempty"`
}

type liveActivityJournal struct {
	journal *eventlog.Log
	after   uint64
}

type workflowHistory struct {
	runs  []*activityWorkflow
	group *activityWorkflow
	turn  int
	byID  map[string]*activityWorkflowStep
	// Older writers identified workflow boundary pairs only by name.
	open map[string][]*activityWorkflowStep
	live *liveActivityJournal
}

func (h *workflowHistory) startGroup(turn int) {
	h.group = nil
	h.turn = turn
	h.byID = make(map[string]*activityWorkflowStep)
	h.open = make(map[string][]*activityWorkflowStep)
}

func (h *workflowHistory) add(ev eventlog.Event, id, name string) *activityWorkflowStep {
	if h.group == nil {
		h.group = &activityWorkflow{Seq: ev.Seq, Turn: h.turn}
		if !ev.At.IsZero() {
			h.group.StartedAt = &ev.At
		}
		h.runs = append(h.runs, h.group)
	}
	status := "incomplete"
	if h.live != nil && ev.Seq > h.live.after {
		status = "in_progress"
	}
	step := &activityWorkflowStep{Name: name, Status: status}
	h.group.Steps = append(h.group.Steps, step)
	if id != "" {
		h.byID[id] = step
	}
	return step
}

func (h *workflowHistory) boundary(ev eventlog.Event, start bool, id, name, status string) {
	if start {
		step := h.add(ev, id, name)
		if id == "" {
			h.open[name] = append(h.open[name], step)
		}
		return
	}
	step := h.byID[id]
	if id == "" {
		items := h.open[name]
		if len(items) != 1 {
			// Repeated overlapping names cannot be paired to an individual
			// call. Preserve the unknown status until every such call has ended.
			if len(items) > 1 {
				items[0] = nil
				h.open[name] = items[:len(items)-1]
			}
			return
		}
		step = items[0]
		delete(h.open, name)
	}
	if step == nil {
		return
	}
	switch status {
	case "completed", "failed", "cancelled", "timed_out":
		step.Status = status
	default:
		step.Status = "ended"
	}
}

func (h *workflowHistory) call(ev eventlog.Event, call eventlog.ToolCallPayload) {
	if call.Name == "" {
		return
	}
	step := h.byID[call.ID]
	if step == nil {
		step = h.add(ev, call.ID, call.Name)
	}
	if strings.EqualFold(call.Name, "Workflow") {
		step.Workflow, _ = call.Arguments["workflow"].(string)
	}
}

func (h *workflowHistory) result(result eventlog.ToolResultPayload) {
	step := h.byID[result.ToolUseID]
	if step == nil {
		return
	}
	if result.IsError {
		if step.Status != "cancelled" && step.Status != "timed_out" {
			step.Status = "failed"
		}
		return
	}
	if step.Status == "in_progress" || step.Status == "incomplete" || step.Status == "ended" {
		step.Status = "completed"
	}
	if strings.EqualFold(step.Name, "Workflow") {
		// The native Workflow tool returns an expanded definition. Its listed
		// steps have not been executed by that operation.
		var plan struct {
			Workflow string           `json:"workflow"`
			Steps    []definitionStep `json:"steps"`
		}
		if json.Unmarshal([]byte(result.Content), &plan) == nil && plan.Workflow != "" && plan.Steps != nil {
			step.Workflow = plan.Workflow
			step.Definition = plan.Steps
		}
	}
}

func projectWorkflowHistory(events []eventlog.Event, live *liveActivityJournal) []*activityWorkflow {
	h := workflowHistory{live: live}
	h.startGroup(0)
	for _, ev := range events {
		switch fact := ev.Data.(type) {
		case eventlog.BoundaryFact:
			if ev.Type == eventlog.TurnStart {
				h.startGroup(fact.Turn)
			}
		case eventlog.ToolWorkflowBounds:
			if fact.Turn != 0 && fact.Turn != h.turn {
				h.startGroup(fact.Turn)
			}
			h.boundary(ev, ev.Type == eventlog.ToolWorkflowStart, fact.CallID, fact.Tool, fact.Status)
		case eventlog.ToolWorkflowAgentFact:
			h.boundary(ev, ev.Type == eventlog.ToolWorkflowAgentStart, "", "Agent · "+fact.Agent, "")
		case eventlog.ToolCallPayload:
			if fact.Turn != 0 && fact.Turn != h.turn {
				h.startGroup(fact.Turn)
			}
			h.call(ev, fact)
		case eventlog.ToolResultPayload:
			h.result(fact)
		case eventlog.Message:
			if len(fact.ToolUse) > 0 && h.turn == 0 {
				h.startGroup(0)
			}
			for _, call := range fact.ToolUse {
				h.call(ev, call)
			}
			for _, result := range fact.ToolResults {
				h.result(result)
			}
		}
	}
	for _, run := range h.runs {
		run.Status = workflowRunStatus(run.Steps)
	}
	slices.Reverse(h.runs)
	return h.runs
}

func workflowRunStatus(steps []*activityWorkflowStep) string {
	// An outstanding invocation keeps a live run open even if an earlier step
	// failed. Without a live generation an unmatched start is incomplete.
	for _, status := range []string{"in_progress", "incomplete", "failed", "timed_out", "cancelled", "ended"} {
		for _, step := range steps {
			if step.Status == status {
				return status
			}
		}
	}
	return "completed"
}
