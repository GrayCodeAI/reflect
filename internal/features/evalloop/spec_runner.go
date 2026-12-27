package evalloop

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	reflectmod "github.com/GrayCodeAI/reflect"
	"github.com/GrayCodeAI/reflect/internal/atif"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// persistTrialEvidence saves common transcript, event, ATIF trajectory, and config artifacts.
func persistTrialEvidence(dir, prompt string, t *Trial, result Result, runErr error, maxTurns int) (atif.Trajectory, error) {
	if result.Provider != "" || result.Model != "" {
		t.Provider, t.Model = result.Provider, result.Model
	}
	t.Output, t.Events = result.Output, len(result.Events)
	t.Duration, t.ReproHash = result.Duration.String(), result.ReproHash
	t.TokensEstimated = result.TokensEstimated
	t.PriceKnown = result.PriceKnown
	t.CostUSD, t.TokensUsed = result.CostUSD, result.TokensUsed
	t.PromptTokens, t.CompletionTokens = result.PromptTokens, result.CompletionTokens
	t.CachedTokens, t.CacheWriteTokens = result.CachedTokens, result.CacheWriteTokens
	if len(result.Transcript) > 0 {
		t.TranscriptPath = filepath.Join(dir, "transcript.json")
		if err := os.WriteFile(t.TranscriptPath, result.Transcript, 0o600); err != nil {
			return atif.Trajectory{}, err
		}
	}
	t.EventsPath = filepath.Join(dir, "events.json")
	if err := SaveJSON(t.EventsPath, result.Events); err != nil {
		return atif.Trajectory{}, err
	}
	if runErr != nil {
		t.Status, t.Detail = "error", runErr.Error()
	}

	traj, err := trialTrajectory(result.Transcript, prompt, *t, result.TokensUsed, result.CostUSD)
	if err != nil {
		return atif.Trajectory{}, err
	}
	t.TrajectoryPath = filepath.Join(dir, "trajectory.json")
	trajData, err := atif.Marshal(traj)
	if err != nil {
		return atif.Trajectory{}, fmt.Errorf("export ATIF trajectory: %w", err)
	}
	if err := os.WriteFile(t.TrajectoryPath, trajData, 0o600); err != nil {
		return atif.Trajectory{}, err
	}
	t.ConfigPath = filepath.Join(dir, "config.json")
	if err := SaveJSON(t.ConfigPath, TrialConfig{
		Task: t.Task, TaskHash: t.TaskHash, Model: t.Model, Provider: t.Provider,
		Prompt: prompt, MaxTurns: maxTurns, ReproHash: t.ReproHash,
		ATIFVersion: atif.PinnedVersion, ReflectVersion: reflectmod.Version,
	}); err != nil {
		return atif.Trajectory{}, err
	}
	return traj, nil
}

// RunSpecTrial executes a multi-file Spec2Repo or ClarifyCodeBench case in an
// isolated temporary workspace, supplies deterministic AskUserQuestion oracle
// answers, overlays held-out TestFiles after the agent completes, and grades
// both clarification timing and VerifyCmd outcomes.
func RunSpecTrial(ctx context.Context, client engine.ChatClient, provider, model string, sc SpecEvalCase, dir string, harness *TrialHarness) (Trial, error) {
	t := Trial{
		Task:     sc.ID,
		TaskHash: sc.Digest(),
		Status:   "completed",
		Provider: provider,
		Model:    model,
		Suite:    sc.Suite,
	}
	if err := sc.validate(); err != nil {
		return t, err
	}

	work, err := os.MkdirTemp("", "reflect-spec-eval-*")
	if err != nil {
		return t, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	if err := writeEvalWorkspaceFiles(work, sc.Files); err != nil {
		return t, err
	}
	if sc.SpecMarkdown != "" || sc.TasksMarkdown != "" {
		specDir := filepath.Join(work, ".reflect", "specs", sc.ID)
		if err := os.MkdirAll(specDir, 0o750); err != nil {
			return t, err
		}
		if sc.SpecMarkdown != "" {
			if err := os.WriteFile(filepath.Join(specDir, "spec.md"), []byte(sc.SpecMarkdown), 0o600); err != nil {
				return t, err
			}
		}
		if sc.TasksMarkdown != "" {
			if err := os.WriteFile(filepath.Join(specDir, "tasks.md"), []byte(sc.TasksMarkdown), 0o600); err != nil {
				return t, err
			}
		}
	}

	trialDir := filepath.Join(dir, sc.ID)
	if err := os.Mkdir(trialDir, 0o700); err != nil {
		return t, err
	}
	t.ArtifactsDir = filepath.Join(trialDir, "artifacts")
	if err := os.Mkdir(t.ArtifactsDir, 0o700); err != nil {
		return t, err
	}
	t.CasePath = filepath.Join(trialDir, "case.json")
	if err := SaveJSON(t.CasePath, sc); err != nil {
		return t, err
	}

	registry, err := NewSpecWorkspaceRegistry(work, harness)
	if err != nil {
		return t, err
	}

	var askMu sync.Mutex
	var askedQuestions []string
	oracleFn := func(question string) string {
		askMu.Lock()
		askedQuestions = append(askedQuestions, question)
		askMu.Unlock()
		lowerQ := strings.ToLower(question)
		for _, c := range sc.Clarifications {
			if c.Keyword != "" && strings.Contains(lowerQ, strings.ToLower(c.Keyword)) {
				return c.Answer
			}
		}
		if len(sc.Clarifications) > 0 {
			return sc.Clarifications[0].Answer
		}
		return "Proceed with clean standard implementation."
	}

	cfg := DefaultConfig()
	cfg.MaxTurns = 16
	rt := NewSessionRuntime(client, provider, model, registry, cfg)
	rt.Harness = harness
	rt.SetupSession = func(sess *engine.Session) {
		sess.SetAskUserFn(func(q string) (string, error) {
			return oracleFn(q), nil
		})
		sess.Tools().SetAskUserQuestionFn(func(_ context.Context, input tool.AskUserInput) (string, error) {
			return oracleFn(input.Question), nil
		})
	}

	result, runErr := rt.Run(ctx, work, sc.Prompt)
	if _, err := persistTrialEvidence(trialDir, sc.Prompt, &t, result, runErr, cfg.MaxTurns); err != nil {
		return t, err
	}

	askMu.Lock()
	askCount := len(askedQuestions)
	askMu.Unlock()
	clarified, earlyScore := scoreClarificationTiming(result.Events, askCount, len(sc.Clarifications) > 0)
	if len(sc.Clarifications) > 0 || askCount > 0 {
		t.Clarified = &clarified
		t.EarlyQuestionScore = earlyScore
	}

	verifier := VerifierResult{Task: t.Task, Status: t.Status, Detail: t.Detail, RecordedAt: time.Now().UTC()}
	if runErr == nil {
		gradeStart := time.Now()
		if err := writeEvalWorkspaceFiles(work, sc.TestFiles); err != nil {
			t.Status, t.Detail = "error", fmt.Sprintf("write held-out test files: %v", err)
			verifier.Status, verifier.Detail = t.Status, t.Detail
		} else {
			verified, verifyOut, verifyErr := runSpecEvalVerifyCmd(ctx, work, sc.VerifyCmd)
			t.GradeDuration = time.Since(gradeStart).String()
			t.Verified = &verified

			gates := []GateResult{{
				Name:   "verify",
				Passed: verified,
				Detail: verifyOut,
			}}
			allPassed := verified
			if len(sc.Clarifications) > 0 {
				earlyOK := clarified && earlyScore >= 1.0
				gates = append(gates, GateResult{
					Name:   "clarify_early",
					Passed: earlyOK,
					Detail: fmt.Sprintf("asked=%v early_score=%.2f", clarified, earlyScore),
				})
				if !clarified {
					allPassed = false
				}
			}

			passedCount := 0
			for _, g := range gates {
				if g.Passed {
					passedCount++
				}
			}
			t.Gates = gates
			t.Score = float64(passedCount) / float64(len(gates))
			if verifyErr != nil && !verified {
				t.Detail = verifyOut
			} else {
				t.Detail = fmt.Sprintf("verify=%v", verified)
				if len(sc.Clarifications) > 0 {
					t.Detail += fmt.Sprintf(" clarified=%v early_score=%.2f", clarified, earlyScore)
				}
			}
			if allPassed {
				t.Status = "passed"
			} else {
				t.Status = "failed"
			}
			verifier = VerifierResult{
				Task:          t.Task,
				Status:        t.Status,
				Passed:        allPassed,
				Score:         t.Score,
				Detail:        t.Detail,
				Gates:         gates,
				GradeDuration: t.GradeDuration,
				RecordedAt:    time.Now().UTC(),
			}
			if verifyOut != "" {
				_ = os.WriteFile(filepath.Join(t.ArtifactsDir, "verify-output.txt"), []byte(verifyOut), 0o600)
			}
		}
	}

	t.VerifierPath = filepath.Join(trialDir, "verifier-result.json")
	if err := SaveJSON(t.VerifierPath, verifier); err != nil {
		return t, err
	}
	return t, SaveJSON(filepath.Join(trialDir, "result.json"), t)
}

func writeEvalWorkspaceFiles(work string, files map[string]string) error {
	for rel, content := range files {
		clean := filepath.Clean(rel)
		if !filepath.IsLocal(clean) || clean == "." {
			return fmt.Errorf("invalid workspace path %q", rel)
		}
		dst := filepath.Join(work, clean)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return fmt.Errorf("mkdir for %s: %w", rel, err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", rel, err)
		}
	}
	return nil
}

func scoreClarificationTiming(events []Event, askCount int, hasClarifications bool) (clarified bool, earlyScore float64) {
	firstAskIdx := -1
	firstWriteIdx := -1
	for i, ev := range events {
		if ev.Type != "tool_use" {
			continue
		}
		if (ev.ToolName == "AskUserQuestion" || ev.ToolName == "ask_user") && firstAskIdx == -1 {
			firstAskIdx = i
		}
		if ev.ToolName == "write_file" && firstWriteIdx == -1 {
			firstWriteIdx = i
		}
	}
	clarified = askCount > 0 || firstAskIdx >= 0
	if !clarified {
		return false, 0.0
	}
	if !hasClarifications {
		return true, 1.0
	}
	if firstAskIdx >= 0 && (firstWriteIdx == -1 || firstAskIdx < firstWriteIdx) {
		return true, 1.0
	}
	return true, 0.5
}

func runSpecEvalVerifyCmd(ctx context.Context, workDir, command string) (bool, string, error) {
	vctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(vctx, "sh", "-c", command) // #nosec G204 -- eval case verify_cmd from validated SpecEvalCase
	cmd.Dir = workDir
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	err := cmd.Run()
	out := strings.TrimSpace(combined.String())
	if err != nil {
		if out == "" {
			out = err.Error()
		}
		return false, out, err
	}
	return true, out, nil
}
