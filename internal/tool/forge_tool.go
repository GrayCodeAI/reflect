package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/forge"
)

// ForgeInput defines actions for ForgeTool (GitHub PR / GitLab MR integration).
type ForgeInput struct {
	Action string `json:"action"`           // status | bind | unbind | list | ready | draft | close | reopen
	Number int    `json:"number,omitempty"` // PR/MR number (0 = current branch)
	Limit  int    `json:"limit,omitempty"`
}

// ForgeTool inspects and manages repository change requests (PRs/MRs) bound to
// the current session via DSH's provider-neutral forge abstraction.
type ForgeTool struct{}

func (ForgeTool) Name() string      { return "Forge" }
func (ForgeTool) Aliases() []string { return []string{"forge", "change_request", "pr_status"} }
func (ForgeTool) RiskLevel() string { return "medium" }
func (ForgeTool) Description() string {
	return "Inspect, bind, list, or change state of GitHub PRs / GitLab MRs in the workspace (actions: status, bind, unbind, list, ready, draft, close, reopen)."
}

func (ForgeTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"action": {Type: "string", Enum: []interface{}{"status", "bind", "unbind", "list", "ready", "draft", "close", "reopen"}, Description: "Forge operation to run"},
			"number": {Type: "integer", Description: "Optional PR/MR number (0 inspects current branch)"},
			"limit":  {Type: "integer", Description: "Max items returned for list action"},
		},
		Required: []string{"action"},
	}
}

func (t ForgeTool) Parameters() map[string]interface{} {
	return t.Schema().ToJSONSchema()
}

func (ForgeTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[ForgeInput]("Forge", input)
	if err != nil {
		return "", err
	}
	tc := GetToolContext(ctx)
	if tc == nil || tc.Forge == nil {
		return "", fmt.Errorf("forge tracker is unavailable in this context")
	}
	tracker := tc.Forge()
	if tracker == nil {
		return "", fmt.Errorf("forge tracker is nil")
	}
	dir := tc.WorkingDir
	prov := tracker.ResolveProvider(ctx, dir)

	switch strings.TrimSpace(p.Action) {
	case "status":
		var snap *forge.ChangeRequestSnapshot
		if p.Number > 0 {
			snap, err = prov.View(ctx, dir, p.Number)
		} else {
			snap, err = tracker.Refresh(ctx, dir)
		}
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(snap, "", "  ")
		return string(raw), nil
	case "bind":
		snap, err := tracker.Bind(ctx, dir, p.Number)
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(snap, "", "  ")
		return string(raw), nil
	case "unbind":
		tracker.Unbind()
		return "Unbound change request from current session.", nil
	case "list":
		snaps, err := prov.ListOpen(ctx, dir, p.Limit)
		if err != nil {
			return "", err
		}
		raw, _ := json.MarshalIndent(snaps, "", "  ")
		return string(raw), nil
	case "ready", "draft", "close", "reopen":
		num := p.Number
		if num <= 0 {
			if ref, _ := tracker.Bound(); ref != nil {
				num = ref.Number
			} else if cur, vErr := prov.ViewCurrent(ctx, dir); vErr == nil && cur != nil {
				num = cur.Ref.Number
			}
		}
		if num <= 0 {
			return "", fmt.Errorf("forge: PR/MR number is required (no bound change request)")
		}
		if err := prov.SetState(ctx, dir, num, p.Action); err != nil {
			return "", err
		}
		return fmt.Sprintf("Applied %q to #%d.", p.Action, num), nil
	default:
		return "", fmt.Errorf("forge: unsupported action %q", p.Action)
	}
}
