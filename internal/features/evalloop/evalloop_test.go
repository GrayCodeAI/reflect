package evalloop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/atif"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// TestSessionRuntimeSmoke drives the real engine agent loop end-to-end with a
// deterministic mock ChatClient (no external credentials), verifying the harness
// collects output, events, and a transcript snapshot. This is the CI smoke path
// for agent-runtime evaluation.
func TestSessionRuntimeSmoke(t *testing.T) {
	callerDir := t.TempDir()
	t.Chdir(callerDir)
	stateDir := t.TempDir()
	storage.SetTestDirs(t, stateDir)
	workDir := t.TempDir()

	client := engine.NewMockClientForTest()
	registry := tool.NewRegistry()
	cfg := DefaultConfig()
	cfg.MaxTurns = 2

	runtime := NewSessionRuntime(client, "eval", "mock-model", registry, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result, err := runtime.Run(ctx, workDir, "summarize this repository")
	if err != nil {
		t.Fatalf("runtime run: %v", err)
	}

	if result.TokensUsed != 15 {
		t.Fatalf("tokens = %d, want 15", result.TokensUsed)
	}
	for _, dir := range []string{callerDir, stateDir, workDir} {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("unexpected writes to %s: %v, %v", dir, entries, err)
		}
	}
	again, err := runtime.Run(ctx, t.TempDir(), "summarize this repository")
	if err != nil || again.ReproHash != result.ReproHash {
		t.Fatalf("repeat = %s (want %s), err %v", again.ReproHash, result.ReproHash, err)
	}
	runtime.Config.MaxTurns++
	changed, err := runtime.Run(ctx, workDir, "summarize this repository")
	if err != nil || changed.ReproHash == result.ReproHash {
		t.Fatalf("changed limits reused hash: %s, %v", changed.ReproHash, err)
	}
	if len(result.Events) == 0 {
		t.Fatal("expected at least one loop event")
	}
	if !strings.Contains(result.Output, "mock") {
		t.Fatalf("expected mock output, got %q", result.Output)
	}
	if len(result.Transcript) == 0 {
		t.Fatal("expected a transcript snapshot")
	}
	if result.Duration <= 0 {
		t.Fatal("expected a positive duration")
	}
}

// TestSessionRuntimeRequiresClient guards the nil-client invariant.
func TestSessionRuntimeRequiresClient(t *testing.T) {
	runtime := NewSessionRuntime(nil, "eval", "mock", nil, DefaultConfig())
	if _, err := runtime.Run(context.Background(), ".", "task"); err == nil {
		t.Fatal("nil client must error")
	}
}

type failingClient struct {
	engine.ChatClient
}

func (failingClient) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, cfg types.ContinuationConfig) (*types.StreamResult, error) {
	ch := make(chan types.RelayStreamEvent, 3)
	ch <- types.RelayStreamEvent{Type: "content", Content: "Partial reply"}
	ch <- types.RelayStreamEvent{Type: "usage", Usage: &types.RelayUsage{PromptTokens: 10, CompletionTokens: 2}}
	ch <- types.RelayStreamEvent{Type: "error", Error: "invalid model"}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func TestRuntimeKeepsPartialStream(t *testing.T) {
	r := NewSessionRuntime(failingClient{}, "eval", "mock", nil, DefaultConfig())
	result, err := r.Run(t.Context(), t.TempDir(), "Read this code")
	if err == nil || !strings.Contains(err.Error(), "invalid model") {
		t.Fatalf("wrong stream error: %v", err)
	}
	if result.TokensUsed != 12 || result.Output != "Partial reply" {
		t.Fatalf("partial output %q (tokens=%d)", result.Output, result.TokensUsed)
	}
	events := 0
	for _, ev := range result.Events {
		if ev.Type == "error" {
			events++
		}
	}
	if events != 1 {
		t.Fatalf("error events = %d", events)
	}
	var msgs []types.RelayMessage
	if err := json.Unmarshal(result.Transcript, &msgs); err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[1].Role != "assistant" || msgs[1].Content != result.Output {
		t.Fatalf("partial transcript: %v", msgs)
	}
}

func TestRuntimeReportsCanceledAndMissingWorkspace(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	r := NewSessionRuntime(engine.NewMockClientForTest(), "eval", "mock", nil, DefaultConfig())
	result, err := r.Run(canceled, t.TempDir(), "Complete the task")
	if !errors.Is(err, context.Canceled) || len(result.Transcript) == 0 {
		t.Fatalf("canceled trial: transcript=%s err=%v", result.Transcript, err)
	}
	if _, err := r.Run(t.Context(), filepath.Join(t.TempDir(), "absent"), "Complete the task"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected workspace validation error, got %v", err)
	}
}

func TestScriptedTrialKeepsLargeFileInline(t *testing.T) {
	ambient := t.TempDir()
	storage.SetTestDirs(t, ambient)
	dir := t.TempDir()
	registry, err := NewWorkspaceRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	padding := strings.Repeat("// normal line of source padding\n", 1950)
	initial := padding + "strings.ToUpper(strings.TrimSpace(input))"
	if err := os.WriteFile(filepath.Join(dir, "label.go"), []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewSessionRuntime(NewScriptedClient(), "local", "fixture", registry, Config{MaxTurns: 4})
	result, err := r.Run(t.Context(), dir, "Normalize the label")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "label.go"))
	if err != nil || string(got) != strings.Replace(initial, "ToUpper", "ToLower", 1) {
		t.Fatalf("scripted client lost file contents: length=%d, want=%d, err=%v", len(got), len(initial), err)
	}
	if !result.TokensEstimated || result.TokensUsed == 0 || result.CostUSD != 0 {
		t.Fatalf("scripted usage: tokens=%d estimated=%t cost=%g", result.TokensUsed, result.TokensEstimated, result.CostUSD)
	}
	entries, err := os.ReadDir(ambient)
	if err != nil || len(entries) != 0 {
		t.Fatalf("trial wrote to caller state: %v, %v", entries, err)
	}
}

// splitUsageClient reports one known usage record (123 prompt / 45
// completion / 30 cache-read / 12 cache-creation / 7 thinking) so split
// threading can be asserted against exact numbers rather than the mock
// client's defaults.
type splitUsageClient struct {
	engine.ChatClient
}

func (splitUsageClient) StreamChatContinue(ctx context.Context, messages []types.RelayMessage, opts types.ChatOptions, cfg types.ContinuationConfig) (*types.StreamResult, error) {
	ch := make(chan types.RelayStreamEvent, 3)
	ch <- types.RelayStreamEvent{Type: "content", Content: "Split usage complete."}
	ch <- types.RelayStreamEvent{Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: 123, CompletionTokens: 45, CacheReadTokens: 30, CacheCreationTokens: 12, ThinkingTokens: 7}}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

// TestATIFTrialExportCarriesTokenSplits: a scripted trial's ATIF
// trajectory carries the prompt/completion split in final_metrics
// (matching the scripted usage, not just the combined total), the
// combined total stays in agent extra for compatibility, and the export
// passes ATIF validation. Result/Trial split fields match the snapshot.
func TestATIFTrialExportCarriesTokenSplits(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	client := splitUsageClient{ChatClient: engine.NewMockClientForTest()}

	rt := NewSessionRuntime(client, "test", "split-model", nil, DefaultConfig())
	result, err := rt.Run(t.Context(), t.TempDir(), "Report your usage splits")
	if err != nil {
		t.Fatalf("runtime run: %v", err)
	}
	if result.PromptTokens != 123 || result.CompletionTokens != 45 || result.TokensUsed != 168 {
		t.Fatalf("result splits = prompt %d completion %d total %d, want 123/45/168",
			result.PromptTokens, result.CompletionTokens, result.TokensUsed)
	}
	if result.CachedTokens != 30 || result.CacheWriteTokens != 12 {
		t.Fatalf("result cache splits = read %d write %d, want 30/12 (snapshot counters fed)",
			result.CachedTokens, result.CacheWriteTokens)
	}

	trial, err := RunTrial(t.Context(), client, "test", "split-model", "Report your usage splits", nil, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("run trial: %v", err)
	}
	if trial.PromptTokens != 123 || trial.CompletionTokens != 45 || trial.TokensUsed != 168 {
		t.Fatalf("trial splits = prompt %d completion %d total %d, want 123/45/168",
			trial.PromptTokens, trial.CompletionTokens, trial.TokensUsed)
	}
	if trial.CachedTokens != 30 || trial.CacheWriteTokens != 12 {
		t.Fatalf("trial cache splits = read %d write %d, want 30/12",
			trial.CachedTokens, trial.CacheWriteTokens)
	}
	if trial.TrajectoryPath == "" {
		t.Fatal("trial must record a trajectory path")
	}
	data, err := os.ReadFile(trial.TrajectoryPath)
	if err != nil {
		t.Fatal(err)
	}
	traj, err := atif.Parse(data)
	if err != nil {
		t.Fatalf("trajectory must validate: %v\n%s", err, data)
	}
	if err := atif.Validate(traj); err != nil {
		t.Fatalf("atif.Validate: %v", err)
	}
	fm := traj.FinalMetrics
	if fm == nil || fm.TotalPromptTokens == nil || *fm.TotalPromptTokens != 123 ||
		fm.TotalCompletionTokens == nil || *fm.TotalCompletionTokens != 45 {
		t.Fatalf("final_metrics splits = %+v, want 123 prompt / 45 completion", fm)
	}
	if fm.TotalCachedTokens == nil || *fm.TotalCachedTokens != 30 {
		t.Fatalf("final_metrics cached = %v, want 30 (cache-bearing usage fed end-to-end)", fm.TotalCachedTokens)
	}
	if got, ok := traj.Agent.Extra["reflect_tokens_used_total"]; !ok || got != float64(168) {
		t.Fatalf("combined extra reflect_tokens_used_total = %v (present %v), want 168", got, ok)
	}
	if got, ok := traj.Agent.Extra["reflect_cache_write_tokens"]; !ok || got != float64(12) {
		t.Fatalf("cache-write extra = %v (present %v), want 12", got, ok)
	}
}

// TestATIFTrialTrajectoryCacheSplits: cache-read maps to the ATIF
// total_cached_tokens field when it is a subset of prompt tokens;
// cache-write has no ATIF field so it stays in agent extra; a
// cache-read larger than the prompt total is withheld from the schema
// field (validator subset rule) and kept explicitly in extra instead.
func TestATIFTrialTrajectoryCacheSplits(t *testing.T) {
	transcript, err := json.Marshal([]types.RelayMessage{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello"},
	})
	if err != nil {
		t.Fatal(err)
	}

	trial := Trial{Model: "m", PromptTokens: 100, CompletionTokens: 25, CachedTokens: 30, CacheWriteTokens: 12}
	traj, err := trialTrajectory(transcript, "hi", trial, 125, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if err := atif.Validate(traj); err != nil {
		t.Fatalf("validate: %v", err)
	}
	fm := traj.FinalMetrics
	if fm.TotalPromptTokens == nil || *fm.TotalPromptTokens != 100 ||
		fm.TotalCompletionTokens == nil || *fm.TotalCompletionTokens != 25 ||
		fm.TotalCachedTokens == nil || *fm.TotalCachedTokens != 30 {
		t.Fatalf("final_metrics = %+v, want 100/25/30 splits", fm)
	}
	if fm.TotalCostUSD == nil || *fm.TotalCostUSD != 0.5 {
		t.Fatalf("final_metrics cost = %v, want 0.5", fm.TotalCostUSD)
	}
	if got := traj.Agent.Extra["reflect_tokens_used_total"]; got != 125 {
		t.Fatalf("combined extra = %v, want 125", got)
	}
	if got := traj.Agent.Extra["reflect_cache_write_tokens"]; got != 12 {
		t.Fatalf("cache-write extra = %v, want 12", got)
	}
	if _, ok := traj.Agent.Extra["reflect_cached_tokens"]; ok {
		t.Fatalf("cache-read must ride the schema field, not extra: %v", traj.Agent.Extra)
	}

	over := Trial{Model: "m", PromptTokens: 10, CompletionTokens: 5, CachedTokens: 99}
	traj2, err := trialTrajectory(transcript, "hi", over, 15, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := atif.Validate(traj2); err != nil {
		t.Fatalf("validate cached>prompt fallback: %v", err)
	}
	if traj2.FinalMetrics.TotalCachedTokens != nil {
		t.Fatalf("cached>prompt must not set the schema field, got %d", *traj2.FinalMetrics.TotalCachedTokens)
	}
	if got := traj2.Agent.Extra["reflect_cached_tokens"]; got != 99 {
		t.Fatalf("cached>prompt extra = %v, want 99", got)
	}

	zero := Trial{Model: "m"}
	traj3, err := trialTrajectory(transcript, "hi", zero, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	fm3 := traj3.FinalMetrics
	if fm3.TotalPromptTokens != nil || fm3.TotalCompletionTokens != nil || fm3.TotalCachedTokens != nil {
		t.Fatalf("zero splits must leave pointers unset, got %+v", fm3)
	}
	if len(traj3.Agent.Extra) != 0 {
		t.Fatalf("zero usage must leave extra empty, got %v", traj3.Agent.Extra)
	}
}

type promptCapture struct {
	engine.ChatClient
	system string
}

func (c *promptCapture) StreamChatContinue(ctx context.Context, msgs []types.RelayMessage, opts types.ChatOptions, cfg types.ContinuationConfig) (*types.StreamResult, error) {
	c.system = opts.System
	return c.ChatClient.StreamChatContinue(ctx, msgs, opts, cfg)
}

func TestTrialContextExcludesCallerHooksAndLearnings(t *testing.T) {
	project := t.TempDir()
	t.Chdir(project)
	storage.SetTestDirs(t, t.TempDir())
	learned := storage.ProjectStateDir(project)
	if err := os.MkdirAll(learned, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(learned, "agents.md"), []byte("Personal project learning marker"), 0o600); err != nil {
		t.Fatal(err)
	}

	callerHooks := hooks.NewRegistry()
	called := false
	callerHooks.Register(hooks.Hook{Event: hooks.EventPreQuery, Fn: func(context.Context, map[string]interface{}) error { called = true; return nil }})
	ctx := hooks.WithRegistry(t.Context(), callerHooks)
	client := &promptCapture{ChatClient: engine.NewMockClientForTest()}
	r := NewSessionRuntime(client, "test", "mock", nil, DefaultConfig())
	if _, err := r.Run(ctx, t.TempDir(), "Summarize this project"); err != nil {
		t.Fatal(err)
	}
	if called || !strings.Contains(client.system, DefaultConfig().SystemPrompt) || strings.Contains(client.system, "Personal project learning marker") {
		t.Fatalf("wrong trial context: hook invoked=%t system=%q", called, client.system)
	}
}

func TestTrialReportsMountedModelAndHashesServices(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	model := engine.HarnessPlugin{Name: "model.fixture", Model: func(engine.ModelBinding) engine.ModelBinding {
		return engine.ModelBinding{Client: engine.OfflineChatClient(), Provider: "offline", Model: "mounted"}
	}}
	provider, err := model.Provider()
	if err != nil {
		t.Fatal(err)
	}
	run := func(host, journal string) Trial {
		t.Helper()
		plan, err := profile.Resolve(engine.HarnessSlots(), append(engine.HarnessAlternatives(), provider), []profile.Layer{{Plugins: []profile.Binding{
			{ID: "model", Plugin: model.Name},
			{ID: "journal", Plugin: journal},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		harness := &TrialHarness{Plan: plan, Mount: func(s *engine.Session) error { return engine.ApplyHarnessPlan(s, plan, model) }}
		trial, err := RunTrial(t.Context(), engine.NewMockClientForTest(), host, "placeholder", "Check the trial", nil, t.TempDir(), harness)
		if err != nil || trial.Status != "completed" || trial.Model != "mounted" || trial.Provider != "offline" || trial.CostUSD != 0 {
			t.Fatalf("wrong mounted trial: %+v, %v", trial, err)
		}
		return trial
	}
	first := run("host-a", "journal.memory")
	if run("host-b", "journal.memory").ReproHash != first.ReproHash {
		t.Fatal("unmounted host identity changed the reproducibility hash")
	}
	if run("host-a", "journal.transient").ReproHash == first.ReproHash {
		t.Fatal("changing the journal binding did not change the reproducibility hash")
	}
}
