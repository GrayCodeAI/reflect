package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
)

const (
	ralphDefaultMaxRounds = 32
	ralphCeilingMaxRounds = 256
	ralphMaxHandoffChars  = 16384
)

// RalphRoundStatus is the closed per-round outcome emitted by a Ralph child.
type RalphRoundStatus string

const (
	RalphContinue RalphRoundStatus = "continue"
	RalphComplete RalphRoundStatus = "complete"
	RalphBlocked  RalphRoundStatus = "blocked"
)

// RalphRoundReport is the validated structured handoff returned by each fresh round.
type RalphRoundReport struct {
	Status    RalphRoundStatus `json:"status"`
	Summary   string           `json:"summary"`
	Evidence  []string         `json:"evidence"`
	NextSteps []string         `json:"next_steps"`
	Blocker   string           `json:"blocker"`
}

// RalphTerminalResult summarizes a finished Ralph convergence loop.
type RalphTerminalResult struct {
	Status        string           `json:"status"` // "complete" | "blocked" | "budget-limited"
	RoundsStarted int              `json:"rounds_started"`
	Report        RalphRoundReport `json:"report"`
}

// ValidateRalphReport enforces DSH's strict structured-handoff invariants.
func ValidateRalphReport(r RalphRoundReport) error {
	if strings.TrimSpace(r.Summary) == "" {
		return fmt.Errorf("ralph: round report summary must be non-empty")
	}
	for _, ev := range r.Evidence {
		if strings.TrimSpace(ev) == "" {
			return fmt.Errorf("ralph: evidence items must be non-empty")
		}
	}
	for _, ns := range r.NextSteps {
		if strings.TrimSpace(ns) == "" {
			return fmt.Errorf("ralph: next_steps items must be non-empty")
		}
	}
	switch r.Status {
	case RalphContinue:
		if len(r.NextSteps) == 0 || strings.TrimSpace(r.Blocker) != "" {
			return fmt.Errorf("ralph: continuing round requires next_steps and empty blocker")
		}
	case RalphComplete:
		if len(r.Evidence) == 0 || len(r.NextSteps) != 0 || strings.TrimSpace(r.Blocker) != "" {
			return fmt.Errorf("ralph: complete round requires evidence, empty next_steps, and empty blocker")
		}
	case RalphBlocked:
		if strings.TrimSpace(r.Blocker) == "" {
			return fmt.Errorf("ralph: blocked round requires a non-empty blocker")
		}
	default:
		return fmt.Errorf("ralph: invalid round status %q (want continue, complete, or blocked)", r.Status)
	}
	raw, err := json.Marshal(r)
	if err == nil && len([]rune(string(raw))) > ralphMaxHandoffChars {
		return fmt.Errorf("ralph: structured handoff exceeds %d chars", ralphMaxHandoffChars)
	}
	return nil
}

// RalphInput is the model-facing payload for RalphTool.
type RalphInput struct {
	Objective string `json:"objective"`
	MaxRounds int    `json:"max_rounds,omitempty"`
}

// RalphTool runs a bounded sequence of fresh isolated child rounds toward an
// objective, passing only the immutable objective and prior validated structured
// handoff between rounds. Ported from DeepSeek-Harness experimental/tool-ralph.
type RalphTool struct{}

func (RalphTool) Name() string      { return "Ralph" }
func (RalphTool) Aliases() []string { return []string{"ralph"} }
func (RalphTool) RiskLevel() string { return "medium" }
func (RalphTool) Description() string {
	return "Iteratively converge toward an objective using fresh isolated child context per round and validated structured handoffs until complete, blocked, or max_rounds is reached."
}

func (RalphTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"objective":  {Type: "string", Description: "Clear immutable objective for the bounded Ralph loop"},
			"max_rounds": {Type: "integer", Description: "Optional round budget (default 32, max 256)"},
		},
		Required: []string{"objective"},
	}
}

func (t RalphTool) Parameters() map[string]interface{} {
	return t.Schema().ToJSONSchema()
}

func (RalphTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[RalphInput]("Ralph", input)
	if err != nil {
		return "", err
	}
	objective := strings.TrimSpace(p.Objective)
	if objective == "" {
		return "", fmt.Errorf("ralph: objective must be non-empty")
	}
	maxRounds := p.MaxRounds
	if maxRounds <= 0 {
		maxRounds = ralphDefaultMaxRounds
	}
	if maxRounds > ralphCeilingMaxRounds {
		return "", fmt.Errorf("ralph: max_rounds (%d) exceeds ceiling %d", maxRounds, ralphCeilingMaxRounds)
	}

	tc := GetToolContext(ctx)
	if tc == nil || (tc.RalphRoundFn == nil && tc.AgentSpawnFn == nil) {
		return "", fmt.Errorf("ralph: no fresh-round runner or AgentSpawnFn available in this context")
	}

	var prev *RalphRoundReport
	for round := 1; round <= maxRounds; round++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var rep RalphRoundReport
		if tc.RalphRoundFn != nil {
			rep, err = tc.RalphRoundFn(ctx, objective, prev, round, maxRounds)
			if err != nil {
				return "", fmt.Errorf("ralph round %d failed: %w", round, err)
			}
		} else {
			prompt := formatRalphRoundPrompt(objective, prev, round, maxRounds)
			res, sErr := tc.AgentSpawnFn(ctx, agentcontracts.SpawnRequest{
				Prompt:      prompt,
				Description: fmt.Sprintf("Ralph round %d/%d", round, maxRounds),
				CWD:         tc.WorkingDir,
			})
			if sErr != nil {
				return "", fmt.Errorf("ralph round %d spawn failed: %w", round, sErr)
			}
			if res.Status == agentcontracts.StatusFailed {
				return "", fmt.Errorf("ralph round %d child failed: %s", round, res.Error)
			}
			rep, err = parseRalphRoundJSON(res.Output)
			if err != nil {
				return "", fmt.Errorf("ralph round %d invalid handoff JSON: %w", round, err)
			}
		}

		if err := ValidateRalphReport(rep); err != nil {
			return "", fmt.Errorf("ralph round %d validation: %w", round, err)
		}
		prevCopy := rep
		prev = &prevCopy

		switch rep.Status {
		case RalphComplete, RalphBlocked:
			term := RalphTerminalResult{
				Status:        string(rep.Status),
				RoundsStarted: round,
				Report:        rep,
			}
			raw, _ := json.MarshalIndent(term, "", "  ")
			return string(raw), nil
		}
	}

	term := RalphTerminalResult{
		Status:        "budget-limited",
		RoundsStarted: maxRounds,
		Report:        *prev,
	}
	raw, _ := json.MarshalIndent(term, "", "  ")
	return string(raw), nil
}

func formatRalphRoundPrompt(objective string, prev *RalphRoundReport, round, maxRounds int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<ralph_round round=\"%d\" max_rounds=\"%d\">\n", round, maxRounds)
	fmt.Fprintf(&b, "Objective: %s\n", objective)
	if prev != nil {
		rawPrev, _ := json.MarshalIndent(prev, "", "  ")
		fmt.Fprintf(&b, "\nPrevious handoff:\n%s\n", string(rawPrev))
	}
	b.WriteString("\nRespond ONLY with valid JSON matching:\n")
	b.WriteString(`{"status":"continue|complete|blocked","summary":"...","evidence":[...],"next_steps":[...],"blocker":"..."}`)
	b.WriteString("\n</ralph_round>")
	return b.String()
}

func parseRalphRoundJSON(raw string) (RalphRoundReport, error) {
	trimmed := strings.TrimSpace(raw)
	if start := strings.IndexByte(trimmed, '{'); start >= 0 {
		if end := strings.LastIndexByte(trimmed, '}'); end > start {
			trimmed = trimmed[start : end+1]
		}
	}
	var rep RalphRoundReport
	if err := json.Unmarshal([]byte(trimmed), &rep); err != nil {
		return RalphRoundReport{}, err
	}
	return rep, nil
}
