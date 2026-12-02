package evalloop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
)

// TrialHarness mounts a selected host profile on an isolated evaluation session.
// A nil harness uses the fixed built-in evaluation prompt, loop and workspace tools.
type TrialHarness struct {
	Plan        profile.Plan
	BuildPrompt func(context.Context, string) (string, error)
	Mount       func(*engine.Session) error
}

func (h *TrialHarness) fileToolEnabled(slot string) bool {
	return h == nil || (h.Plan.Choice("tools") == "tools.standard" && h.Plan.Enabled(slot))
}

// The effective prompt and confined tool schemas are already part of the replay
// hash. Include only service bindings that affect the trial.
func (h *TrialHarness) services() []profile.Row {
	if h == nil {
		return nil
	}
	var rows []profile.Row
	for _, row := range h.Plan.Rows() {
		switch row.ID {
		case "model", "loop", "journal":
			rows = append(rows, row)
		}
	}
	return rows
}

// Trial records the evidence and verdict for one independent session.
type Trial struct {
	Task            string  `json:"task"`
	CasePath        string  `json:"case_path,omitempty"`
	TaskHash        string  `json:"task_hash,omitempty"`
	Status          string  `json:"status"` // passed, failed, error, or completed (ungraded prompt)
	Detail          string  `json:"detail,omitempty"`
	Model           string  `json:"model"`
	Provider        string  `json:"provider"`
	Output          string  `json:"output"`
	Events          int     `json:"events"`
	TokensEstimated bool    `json:"tokens_estimated"`
	TokensUsed      int     `json:"tokens_used"`
	CostUSD         float64 `json:"cost_usd"`
	Duration        string  `json:"duration"` // agent time, excluding grading
	GradeDuration   string  `json:"grade_duration,omitempty"`
	TranscriptPath  string  `json:"transcript_path,omitempty"`
	EventsPath      string  `json:"events_path,omitempty"`
	SourcePath      string  `json:"source_path,omitempty"`
	ReproHash       string  `json:"repro_hash,omitempty"`
}

// SaveJSON writes one private artifact inside a freshly allocated run directory.
func SaveJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// RunTrial keeps the agent's writable workspace separate from the case definition,
// verifier and evidence. Reported errors from the agent or grader are trial outcomes.
// A returned error means the host could not set up a trial or persist its evidence.
func RunTrial(ctx context.Context, client engine.ChatClient, provider, model, prompt string, task *Case, dir string, harness *TrialHarness) (Trial, error) {
	t := Trial{Task: "prompt", Status: "completed", Provider: provider, Model: model}
	work, err := os.MkdirTemp("", "reflect-eval-work-*")
	if err != nil {
		return t, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	if task != nil {
		if err := task.validate(); err != nil {
			return t, err
		}
		t.Task, t.TaskHash, prompt = task.ID, task.Digest(), task.Prompt
		if err := os.WriteFile(filepath.Join(work, task.File), []byte(task.Source), 0o600); err != nil {
			return t, err
		}
	}
	dir = filepath.Join(dir, t.Task)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return t, err
	}
	if task != nil {
		t.CasePath = filepath.Join(dir, "case.json")
		if err := SaveJSON(t.CasePath, task); err != nil {
			return t, err
		}
	}
	registry, err := newWorkspaceRegistry(work, harness)
	if err != nil {
		return t, err
	}
	cfg := DefaultConfig()
	cfg.MaxTurns = 12
	rt := NewSessionRuntime(client, provider, model, registry, cfg)
	rt.Harness = harness
	result, runErr := rt.Run(ctx, work, prompt)
	if result.Provider != "" || result.Model != "" {
		t.Provider, t.Model = result.Provider, result.Model
	}
	t.Output, t.Events = result.Output, len(result.Events)
	t.Duration, t.ReproHash = result.Duration.String(), result.ReproHash
	t.TokensEstimated = result.TokensEstimated
	t.CostUSD, t.TokensUsed = result.CostUSD, result.TokensUsed
	if len(result.Transcript) > 0 {
		t.TranscriptPath = filepath.Join(dir, "transcript.json")
		if err := os.WriteFile(t.TranscriptPath, result.Transcript, 0o600); err != nil {
			return t, err
		}
	}
	t.EventsPath = filepath.Join(dir, "events.json")
	if err := SaveJSON(t.EventsPath, result.Events); err != nil {
		return t, err
	}
	if runErr != nil {
		t.Status, t.Detail = "error", runErr.Error()
	}
	if task != nil {
		source, err := os.ReadFile(filepath.Join(work, task.File))
		if err != nil {
			return t, fmt.Errorf("read submitted source: %w", err)
		}
		// Users may store artifacts inside a Go module. Keep submitted source
		// out of later go build or go test package discovery.
		t.SourcePath = filepath.Join(dir, task.File+".txt")
		if err := os.WriteFile(t.SourcePath, source, 0o600); err != nil {
			return t, err
		}
		if runErr == nil {
			start := time.Now()
			passed, detail, err := Grade(ctx, source, task.Function, task.Inputs, task.Expected)
			t.GradeDuration = time.Since(start).String()
			switch {
			case err != nil:
				t.Status, t.Detail = "error", err.Error()
			case passed:
				t.Status, t.Detail = "passed", detail
			default:
				t.Status, t.Detail = "failed", detail
			}
		}
	}
	return t, SaveJSON(filepath.Join(dir, "result.json"), t)
}
