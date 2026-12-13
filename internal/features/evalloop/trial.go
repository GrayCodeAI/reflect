package evalloop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	reflectmod "github.com/GrayCodeAI/reflect"
	"github.com/GrayCodeAI/reflect/internal/atif"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/types"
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
	Task            string `json:"task"`
	CasePath        string `json:"case_path,omitempty"`
	TaskHash        string `json:"task_hash,omitempty"`
	Status          string `json:"status"` // passed, failed, error, or completed (ungraded prompt)
	Detail          string `json:"detail,omitempty"`
	Model           string `json:"model"`
	Provider        string `json:"provider"`
	Output          string `json:"output"`
	Events          int    `json:"events"`
	TokensEstimated bool   `json:"tokens_estimated"`
	TokensUsed      int    `json:"tokens_used"`
	// Per-axis token splits behind TokensUsed (cache-read / cache-write
	// from the session cost snapshot). Zero means unset.
	PromptTokens     int     `json:"prompt_tokens,omitempty"`
	CompletionTokens int     `json:"completion_tokens,omitempty"`
	CachedTokens     int     `json:"cached_tokens,omitempty"`
	CacheWriteTokens int     `json:"cache_write_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd"`
	Duration         string  `json:"duration"` // agent time, excluding grading
	GradeDuration    string  `json:"grade_duration,omitempty"`
	TranscriptPath   string  `json:"transcript_path,omitempty"`
	EventsPath       string  `json:"events_path,omitempty"`
	SourcePath       string  `json:"source_path,omitempty"`
	ReproHash        string  `json:"repro_hash,omitempty"`
	// Harbor-style trial layout (P1-10): config.json pins model/config,
	// trajectory.json is the ATIF-v1.8 export, artifacts/ holds recorded
	// outputs, verifier-result.json is the scorer verdict. Legacy paths
	// above (transcript/events/source/result) are kept for compatibility.
	ConfigPath     string       `json:"config_path,omitempty"`
	TrajectoryPath string       `json:"trajectory_path,omitempty"`
	ArtifactsDir   string       `json:"artifacts_dir,omitempty"`
	VerifierPath   string       `json:"verifier_path,omitempty"`
	ArtifactSHA256 string       `json:"artifact_sha256,omitempty"`
	Score          float64      `json:"score,omitempty"`
	Gates          []GateResult `json:"gates,omitempty"`
}

// TrialConfig is the pinned configuration recorded for one trial
// (config.json). Model/provider/task hash/repro hash make a published
// results table reproducible per version.
type TrialConfig struct {
	Task           string `json:"task"`
	TaskHash       string `json:"task_hash,omitempty"`
	Model          string `json:"model"`
	Provider       string `json:"provider"`
	Prompt         string `json:"prompt"`
	MaxTurns       int    `json:"max_turns"`
	ReproHash      string `json:"repro_hash,omitempty"`
	ATIFVersion    string `json:"atif_version"`
	ReflectVersion string `json:"reflect_version"`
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
	t.ArtifactsDir = filepath.Join(dir, "artifacts")
	if err := os.Mkdir(t.ArtifactsDir, 0o700); err != nil {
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
	t.PromptTokens, t.CompletionTokens = result.PromptTokens, result.CompletionTokens
	t.CachedTokens, t.CacheWriteTokens = result.CachedTokens, result.CacheWriteTokens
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

	// Harbor-style evidence: ATIF trajectory + pinned config. The ATIF
	// export is derived from the recorded transcript; a transcript that
	// cannot be exported is an evidence-persistence failure.
	traj, err := trialTrajectory(result.Transcript, prompt, t, result.TokensUsed, result.CostUSD)
	if err != nil {
		return t, err
	}
	t.TrajectoryPath = filepath.Join(dir, "trajectory.json")
	trajData, err := atif.Marshal(traj)
	if err != nil {
		return t, fmt.Errorf("export ATIF trajectory: %w", err)
	}
	if err := os.WriteFile(t.TrajectoryPath, trajData, 0o600); err != nil {
		return t, err
	}
	t.ConfigPath = filepath.Join(dir, "config.json")
	if err := SaveJSON(t.ConfigPath, TrialConfig{
		Task: t.Task, TaskHash: t.TaskHash, Model: t.Model, Provider: t.Provider,
		Prompt: prompt, MaxTurns: cfg.MaxTurns, ReproHash: t.ReproHash,
		ATIFVersion: atif.PinnedVersion, ReflectVersion: reflectmod.Version,
	}); err != nil {
		return t, err
	}

	verifier := VerifierResult{Task: t.Task, Status: t.Status, Detail: t.Detail, RecordedAt: time.Now().UTC()}
	if task != nil {
		source, err := os.ReadFile(filepath.Join(work, task.File))
		if err != nil {
			return t, fmt.Errorf("read submitted source: %w", err)
		}
		// Users may store artifacts inside a Go module. Keep submitted source
		// out of later go build or go test package discovery (legacy .txt),
		// and record the canonical artifact under artifacts/<file>.
		t.SourcePath = filepath.Join(dir, task.File+".txt")
		if err := os.WriteFile(t.SourcePath, source, 0o600); err != nil {
			return t, err
		}
		artifactPath := filepath.Join(t.ArtifactsDir, task.File)
		if err := os.WriteFile(artifactPath, source, 0o600); err != nil {
			return t, err
		}
		t.ArtifactSHA256 = artifactSHA256(source)
		if runErr == nil {
			start := time.Now()
			score, serr := DefaultScorer(ctx, ScoredInput{
				Trajectory: traj, Trial: t, Case: task, Source: source, ArtifactPath: artifactPath,
			})
			t.GradeDuration = time.Since(start).String()
			switch {
			case serr != nil:
				t.Status, t.Detail = "error", serr.Error()
				verifier = VerifierResult{
					Task: t.Task, Status: "error", Detail: serr.Error(),
					GradeDuration: t.GradeDuration, ArtifactSHA256: t.ArtifactSHA256, RecordedAt: time.Now().UTC(),
				}
			default:
				t.Score, t.Gates = score.Score, score.Gates
				if score.Passed {
					t.Status = "passed"
				} else {
					t.Status = "failed"
				}
				t.Detail = score.Detail
				verifier = verifierResultFromScore(t.Task, score, time.Since(start), source, false)
			}
		} else {
			verifier.Status, verifier.Detail, verifier.ArtifactSHA256 = t.Status, t.Detail, t.ArtifactSHA256
		}
	} else {
		verifier.Status = "ungraded"
		verifier.Gates = []GateResult{{Name: "verifier", Passed: false, Detail: "ungraded prompt trial"}}
	}
	t.VerifierPath = filepath.Join(dir, "verifier-result.json")
	if err := SaveJSON(t.VerifierPath, verifier); err != nil {
		return t, err
	}
	return t, SaveJSON(filepath.Join(dir, "result.json"), t)
}

// trialTrajectory exports the recorded transcript to ATIF. An empty
// transcript (canceled before any turn persisted) still yields the single
// user prompt step so the artifact validates.
func trialTrajectory(transcript []byte, prompt string, t Trial, tokensUsed int, costUSD float64) (atif.Trajectory, error) {
	var msgs []types.RelayMessage
	if len(transcript) > 0 {
		if err := json.Unmarshal(transcript, &msgs); err != nil {
			return atif.Trajectory{}, fmt.Errorf("decode transcript for ATIF export: %w", err)
		}
	}
	if len(msgs) == 0 {
		msgs = []types.RelayMessage{{Role: "user", Content: prompt}}
	}
	opts := atif.ConvertOptions{AgentVersion: reflectmod.Version, ModelName: t.Model}
	// ATIF final_metrics keeps the prompt/completion/cached axes separate,
	// so thread the per-axis splits from the cost snapshot (copied onto the
	// Trial in RunTrial) into their schema fields. The combined count also
	// stays as agent extra for backward compatibility.
	if t.PromptTokens > 0 {
		promptTokens := t.PromptTokens
		opts.PromptTokens = &promptTokens
	}
	if t.CompletionTokens > 0 {
		completionTokens := t.CompletionTokens
		opts.CompletionTokens = &completionTokens
	}
	extra := map[string]any{}
	if tokensUsed > 0 {
		extra["reflect_tokens_used_total"] = tokensUsed
	}
	if t.CachedTokens > 0 {
		// ATIF requires cached_tokens to be a subset of prompt_tokens when
		// both are set; a provider reporting cache reads disjoint from its
		// prompt count goes to extra instead of failing validation.
		if t.PromptTokens == 0 || t.CachedTokens <= t.PromptTokens {
			cachedTokens := t.CachedTokens
			opts.CachedTokens = &cachedTokens
		} else {
			extra["reflect_cached_tokens"] = t.CachedTokens
		}
	}
	if t.CacheWriteTokens > 0 {
		// ATIF-v1.8 final_metrics has no cache-write field.
		extra["reflect_cache_write_tokens"] = t.CacheWriteTokens
	}
	if len(extra) > 0 {
		opts.Extra = extra
	}
	if costUSD > 0 {
		opts.CostUSD = &costUSD
	}
	return atif.FromMessages(msgs, opts)
}
