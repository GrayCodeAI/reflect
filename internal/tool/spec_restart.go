package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/spec"
)

// SpecRestartTool archives a diverged spec attempt, captures structured
// learnings into learnings.md, optionally carries approved HTML mockups, and
// resets the spec workflow back to Proposal. Always gated by an explicit user
// confirmation prompt in SpecWorkflowGuard.
type SpecRestartTool struct{}

// SpecRestartInput is the typed input for SpecRestartTool.
type SpecRestartInput struct {
	Reason      string `json:"reason"`
	WhatWorked  string `json:"what_worked,omitempty"`
	Constraints string `json:"constraints,omitempty"`
	KeepMockups *bool  `json:"keep_mockups,omitempty"`
}

func (SpecRestartTool) Name() string      { return "SpecRestart" }
func (SpecRestartTool) Aliases() []string { return []string{"spec_restart", "restart_spec"} }
func (SpecRestartTool) Description() string {
	return "Archive the current diverged /spec attempt, record structured learnings into learnings.md, optionally keep approved mockups, and restart the spec workflow cleanly from Proposal. Requires explicit user confirmation."
}

func (SpecRestartTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"reason":       {Type: "string", Description: "Why the current attempt diverged and should be restarted."},
			"what_worked":  {Type: "string", Description: "Parts of the attempt or design that worked well and should be preserved."},
			"constraints":  {Type: "string", Description: "New architectural or product constraints learned from the attempt."},
			"keep_mockups": {Type: "boolean", Description: "Whether to carry mockups/ into the fresh spec attempt (default: true)."},
		},
		Required: []string{"reason"},
	}
}

func (SpecRestartTool) Parameters() map[string]interface{} {
	return specRestartSchema.ToJSONSchema()
}

var specRestartSchema = SpecRestartTool{}.Schema()

func (SpecRestartTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[SpecRestartInput]("SpecRestart", input)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(p.Reason) == "" {
		return "", fmt.Errorf("reason is required to restart a spec")
	}
	slug, err := specSlug(ctx)
	if err != nil {
		return "", err
	}
	if slug == "" {
		return "", fmt.Errorf("no active spec to restart")
	}
	cwd, err := workspaceDir(ctx)
	if err != nil {
		return "", err
	}
	keepMockups := true
	if p.KeepMockups != nil {
		keepMockups = *p.KeepMockups
	}
	mockup.DefaultManager().Stop(slug)

	res, err := spec.ArchiveAndRestart(cwd, slug, spec.RestartOptions{
		Reason:      p.Reason,
		WhatWorked:  p.WhatWorked,
		Constraints: p.Constraints,
		KeepMockups: keepMockups,
	})
	if err != nil {
		return "", err
	}
	if tc := GetToolContext(ctx); tc != nil && tc.SpecRestartStage != nil {
		tc.SpecRestartStage(res.NewSlug)
	} else if err := setSpecSlug(ctx, res.NewSlug); err != nil {
		return "", err
	}
	b, _ := json.Marshal(res)
	return string(b), nil
}
