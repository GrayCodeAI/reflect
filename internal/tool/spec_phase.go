package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/spec"
)

// SpecAdvancePhaseTool checks tasks.md progress for the current implementation
// phase and advances the session phase checkpoint one slice at a time.
type SpecAdvancePhaseTool struct{}

// SpecAdvancePhaseInput is the typed input for SpecAdvancePhaseTool.
type SpecAdvancePhaseInput struct {
	Action string `json:"action,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

func (SpecAdvancePhaseTool) Name() string { return "SpecAdvancePhase" }
func (SpecAdvancePhaseTool) Aliases() []string {
	return []string{"spec_advance_phase", "advance_phase"}
}

func (SpecAdvancePhaseTool) Description() string {
	return "Check current phase progress in tasks.md (action='status') or advance to the next implementation phase checkpoint (action='advance', default) once the current phase's tasks are verified and checked off."
}

func (SpecAdvancePhaseTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"action": {Type: "string", Enum: []interface{}{"advance", "status"}, Description: "advance (default) moves to the next phase; status reports tasks in each phase."},
			"force":  {Type: "boolean", Description: "Allow advancing even if unchecked tasks remain in the current phase (default: false)."},
		},
	}
}

func (SpecAdvancePhaseTool) Parameters() map[string]interface{} {
	return specAdvancePhaseSchema.ToJSONSchema()
}

var specAdvancePhaseSchema = SpecAdvancePhaseTool{}.Schema()

type phaseSlice struct {
	Name      string
	Tasks     []spec.Task
	Completed int
	Remaining []string
}

func groupTasksByPhase(tasks []spec.Task) []phaseSlice {
	var order []string
	byName := make(map[string]*phaseSlice)
	for _, t := range tasks {
		name := strings.TrimSpace(t.Phase)
		if name == "" {
			name = "General"
		}
		ps, ok := byName[name]
		if !ok {
			ps = &phaseSlice{Name: name}
			byName[name] = ps
			order = append(order, name)
		}
		ps.Tasks = append(ps.Tasks, t)
		if t.Completed {
			ps.Completed++
		} else {
			ps.Remaining = append(ps.Remaining, t.Description)
		}
	}
	out := make([]phaseSlice, 0, len(order))
	for _, name := range order {
		out = append(out, *byName[name])
	}
	return out
}

func (SpecAdvancePhaseTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[SpecAdvancePhaseInput]("SpecAdvancePhase", input)
	if err != nil {
		return "", err
	}
	action := strings.ToLower(strings.TrimSpace(p.Action))
	if action == "" {
		action = "advance"
	}

	tc := GetToolContext(ctx)
	if tc == nil || tc.SpecPhaseGet == nil {
		return "", fmt.Errorf("spec phase tracking not configured")
	}
	dir, err := specDir(ctx)
	if err != nil {
		return "", err
	}

	cur, total := tc.SpecPhaseGet()
	var phases []phaseSlice
	if data, readErr := os.ReadFile(filepath.Join(dir, "tasks.md")); readErr == nil { // #nosec G304 -- validated spec dir
		phases = groupTasksByPhase(spec.ParseTasks(string(data)))
		if total == 0 {
			total = len(phases)
		}
	}

	switch action {
	case "status":
		return formatPhaseStatus(cur, total, phases), nil

	case "advance":
		if tc.SpecPhaseAdvance == nil {
			return "", fmt.Errorf("spec phase advance not configured")
		}
		if total == 0 {
			return "No numbered phases detected in tasks.md.", nil
		}
		if cur >= 1 && cur <= len(phases) && len(phases[cur-1].Remaining) > 0 && !p.Force {
			return fmt.Sprintf("Phase %d/%d (%s) still has %d unchecked task(s) in tasks.md:\n- %s\nFinish and check them off first, or pass force=true to defer.",
				cur, total, phases[cur-1].Name, len(phases[cur-1].Remaining), strings.Join(phases[cur-1].Remaining, "\n- ")), nil
		}
		if cur >= total {
			return fmt.Sprintf("All %d phase(s) complete.\n\n%s", total, formatPhaseStatus(cur, total, phases)), nil
		}
		nextCur, nextTotal := tc.SpecPhaseAdvance()
		var b strings.Builder
		fmt.Fprintf(&b, "Advanced to Phase %d/%d.", nextCur, nextTotal)
		if nextCur >= 1 && nextCur <= len(phases) {
			ps := phases[nextCur-1]
			fmt.Fprintf(&b, " Next slice: **%s** (%d/%d complete)", ps.Name, ps.Completed, len(ps.Tasks))
			if len(ps.Remaining) > 0 {
				b.WriteString("\nRemaining tasks:\n")
				for _, r := range ps.Remaining {
					fmt.Fprintf(&b, "- [ ] %s\n", r)
				}
			}
		}
		return strings.TrimSpace(b.String()), nil

	default:
		return "", fmt.Errorf("unknown action %q (want 'advance' or 'status')", p.Action)
	}
}

func formatPhaseStatus(cur, total int, phases []phaseSlice) string {
	var b strings.Builder
	if total > 0 {
		fmt.Fprintf(&b, "Current phase: %d/%d\n", cur, total)
	}
	if len(phases) == 0 {
		b.WriteString("No tasks found in tasks.md.")
		return strings.TrimSpace(b.String())
	}
	for i, ps := range phases {
		marker := "  "
		if i+1 == cur {
			marker = "▸ "
		}
		fmt.Fprintf(&b, "%sPhase %d: %s (%d/%d complete)\n", marker, i+1, ps.Name, ps.Completed, len(ps.Tasks))
		for _, r := range ps.Remaining {
			fmt.Fprintf(&b, "    - [ ] %s\n", r)
		}
	}
	return strings.TrimSpace(b.String())
}
