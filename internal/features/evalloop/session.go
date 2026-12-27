package evalloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// SessionRuntime drives the real engine.Session agent loop with an injected
// ChatClient. It is the production Runtime for end-to-end agent evaluation.
type SessionRuntime struct {
	// Client is the LLM backend. Use a provider-bound client for real evals or
	// a deterministic mock for CI smoke runs.
	Client engine.ChatClient
	// Provider and Model identify the backend for reporting.
	Provider string
	Model    string
	// Registry supplies the tool surface the loop can call.
	Registry *tool.Registry
	// Config carries loop limits and the system prompt.
	Config Config
	// Harness configures service bindings for a profiled trial.
	Harness *TrialHarness
	// SetupSession optionally attaches per-trial callbacks (such as ClarifyCodeBench
	// AskUserQuestion oracles) before the first turn starts.
	SetupSession func(*engine.Session)
}

// NewSessionRuntime builds a SessionRuntime.
func NewSessionRuntime(client engine.ChatClient, provider, model string, registry *tool.Registry, cfg Config) *SessionRuntime {
	return &SessionRuntime{Client: client, Provider: provider, Model: model, Registry: registry, Config: cfg}
}

// Run drives the real agent loop for prompt inside workDir. It creates a
// session bound to workDir, streams the loop to completion, and snapshots the
// transcript. The caller is responsible for running in an isolated directory.
func (r *SessionRuntime) Run(ctx context.Context, workDir, prompt string) (Result, error) {
	if r == nil || r.Client == nil {
		return Result{}, fmt.Errorf("evalloop: client is required")
	}
	systemPrompt := r.Config.SystemPrompt
	if systemPrompt == "" {
		systemPrompt = DefaultConfig().SystemPrompt
	}
	registry := r.Registry
	if registry == nil {
		registry = tool.NewRegistry()
	}

	if workDir == "" {
		return Result{}, fmt.Errorf("evalloop: working directory is required")
	}
	dir, err := filepath.Abs(workDir)
	if err != nil {
		return Result{}, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return Result{}, fmt.Errorf("evalloop: workspace: %w", err)
	}
	if !info.IsDir() {
		return Result{}, fmt.Errorf("evalloop: %q is not a directory", dir)
	}
	if r.Harness != nil && r.Harness.BuildPrompt != nil {
		systemPrompt, err = r.Harness.BuildPrompt(ctx, dir)
		if err != nil {
			return Result{}, err
		}
	}
	schemas, err := json.Marshal(registry.RelayTools())
	if err != nil {
		return Result{}, fmt.Errorf("evalloop: tool schemas: %w", err)
	}
	stateDir, err := os.MkdirTemp("", "reflect-eval-state-*")
	if err != nil {
		return Result{}, fmt.Errorf("evalloop: create trial state: %w", err)
	}
	defer func() { _ = os.RemoveAll(stateDir) }()

	start := time.Now()
	sess := engine.NewEvaluationSession(r.Client, r.Provider, r.Model, systemPrompt, registry, dir, stateDir, maxGradeSource)
	if r.Harness != nil {
		if r.Harness.Mount == nil {
			return Result{}, errors.New("evalloop: missing harness mount")
		}
		if err := r.Harness.Mount(sess); err != nil {
			return Result{}, fmt.Errorf("evalloop: mount harness: %w", err)
		}
	}
	allowWorkspaceFileTools(sess, registry)
	if r.SetupSession != nil {
		r.SetupSession(sess)
	}
	if r.Config.MaxTurns != 0 {
		if err := sess.SetMaxTurns(r.Config.MaxTurns); err != nil {
			return Result{}, err
		}
	}
	sess.AddUser(prompt)

	result := Result{Model: sess.Model(), Provider: sess.Provider()}
	var output, partial, thinking strings.Builder
	var runErr error
	ch, err := sess.Stream(ctx)
	if err != nil {
		runErr = fmt.Errorf("evalloop: start stream: %w", err)
	} else {
		for ev := range ch {
			result.Events = append(result.Events, Event{
				Type: ev.Type, Content: ev.Content, Timestamp: time.Now(),
				ToolName: ev.ToolName, ToolID: ev.ToolID,
				ToolState: string(ev.ToolState), ToolReason: string(ev.ToolReason), Usage: ev.Usage,
			})
			switch ev.Type {
			case "content":
				partial.WriteString(ev.Content)
			case "usage":
				if ev.Usage != nil && ev.Usage.Estimated {
					result.TokensEstimated = true
				}
			case "thinking":
				thinking.WriteString(ev.Content)
			case "tool_result":
				output.WriteString(partial.String())
				partial.Reset()
				thinking.Reset()
			case "retry":
				partial.Reset()
				thinking.Reset()
			case "error":
				runErr = fmt.Errorf("evalloop: %s", ev.Content)
			}
		}
	}
	if ctx.Err() != nil {
		runErr = ctx.Err()
	}
	output.WriteString(partial.String())
	result.Output = output.String()
	result.Duration = time.Since(start)
	usage := sess.CostValue().Snapshot()
	// Local fixture and diagnostic responses carry no provider charge.
	if _, scripted := sess.ChatLLM().Client().(scriptedClient); !scripted && result.Provider != "offline" {
		result.CostUSD = usage.TotalCostUSD
		result.PriceKnown = !usage.Unpriced && (usage.PromptTokens > 0 || usage.CompletionTokens > 0)
	}
	result.TokensUsed = usage.PromptTokens + usage.CompletionTokens
	result.PromptTokens = usage.PromptTokens
	result.CompletionTokens = usage.CompletionTokens
	result.CachedTokens = usage.CacheReadTokens
	result.CacheWriteTokens = usage.CacheWriteTokens

	// Only completed turns reach session persistence. Preserve the in-flight
	// assistant response in the offline artifact when a stream fails midway.
	msgs := sess.Persistence().Messages()
	if runErr != nil && (partial.Len() > 0 || thinking.Len() > 0) &&
		(len(msgs) == 0 || msgs[len(msgs)-1].Role != "assistant") {
		msgs = append(msgs, types.RelayMessage{Role: "assistant", Content: partial.String(), Thinking: thinking.String()})
	}
	result.Transcript, err = json.MarshalIndent(msgs, "", "  ")
	if err != nil {
		return result, errors.Join(runErr, fmt.Errorf("evalloop: snapshot transcript: %w", err))
	}
	inputs := Inputs{
		Model: result.Model, Provider: result.Provider, Prompt: prompt,
		ConfigVersion: evalConfigVersion, SystemPrompt: systemPrompt,
		MaxTurns: r.Config.MaxTurns, ToolSchemas: string(schemas),
		Services: r.Harness.services(),
	}
	if runErr != nil {
		inputs.Error = runErr.Error()
	}
	result.ReproHash = ReproHashOf(inputs, result.Transcript)
	return result, runErr
}

// evalConfigVersion is bumped whenever loop limits or system-prompt semantics
// change, so reproducibility hashes are invalidated across versions.
const evalConfigVersion = 2
