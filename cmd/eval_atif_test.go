package cmd

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/atif"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/spf13/cobra"
)

func runEvalExportForTest(t *testing.T, id string) atif.Trajectory {
	t.Helper()
	exportSessionID = id
	exportTranscriptPath = ""
	exportOutputPath = ""
	exportModel = ""
	t.Cleanup(func() {
		exportSessionID = ""
		exportTranscriptPath = ""
		exportOutputPath = ""
		exportModel = ""
	})

	cmd := &cobra.Command{}
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	if err := runEvalExport(cmd, nil); err != nil {
		t.Fatalf("runEvalExport(%s): %v", id, err)
	}
	var traj atif.Trajectory
	if err := json.Unmarshal(buf.Bytes(), &traj); err != nil {
		t.Fatalf("export output is not ATIF JSON: %v\n%s", err, buf.String())
	}
	return traj
}

func intVal(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

// `reflect eval export --session` emits the persisted token splits
// (prompt/completion/cache) in final_metrics, mirroring the evalloop
// trial mapping for cache-read/cache-write overflow into agent extra.
func TestEvalExportSessionCarriesTokenSplits(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")

	msgs := []session.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello"},
	}
	splits := &session.Session{
		ID: "atif-splits", Model: "m", Provider: "p", SpentUSD: 0.25,
		PromptTokens: 1000, CompletionTokens: 200,
		CacheReadTokens: 800, CacheWriteTokens: 100,
		Messages: msgs,
	}
	if err := session.Save(splits); err != nil {
		t.Fatal(err)
	}

	traj := runEvalExportForTest(t, splits.ID)
	if traj.FinalMetrics == nil {
		t.Fatal("export has no final_metrics")
	}
	fm := traj.FinalMetrics
	if got := intVal(fm.TotalPromptTokens); got != 1000 {
		t.Errorf("total_prompt_tokens = %d, want 1000", got)
	}
	if got := intVal(fm.TotalCompletionTokens); got != 200 {
		t.Errorf("total_completion_tokens = %d, want 200", got)
	}
	if got := intVal(fm.TotalCachedTokens); got != 800 {
		t.Errorf("total_cached_tokens = %d, want 800", got)
	}
	if fm.TotalCostUSD == nil || *fm.TotalCostUSD != 0.25 {
		t.Errorf("total_cost_usd = %v, want 0.25", fm.TotalCostUSD)
	}
	if got, ok := traj.Agent.Extra["reflect_cache_write_tokens"].(float64); !ok || got != 100 {
		t.Errorf("agent extra reflect_cache_write_tokens = %v, want 100", traj.Agent.Extra["reflect_cache_write_tokens"])
	}
}

// A legacy session without persisted splits exports exactly as before:
// cost only, splits null (omitted).
func TestEvalExportLegacySessionOmitsTokenSplits(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")

	legacy := &session.Session{
		ID: "atif-legacy", Model: "m", Provider: "p", SpentUSD: 0.25,
		Messages: []session.Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: "hello"},
		},
	}
	if err := session.Save(legacy); err != nil {
		t.Fatal(err)
	}

	traj := runEvalExportForTest(t, legacy.ID)
	if traj.FinalMetrics == nil {
		t.Fatal("export has no final_metrics")
	}
	fm := traj.FinalMetrics
	if fm.TotalPromptTokens != nil || fm.TotalCompletionTokens != nil || fm.TotalCachedTokens != nil {
		t.Errorf("legacy splits must stay null, got prompt=%v completion=%v cached=%v",
			intVal(fm.TotalPromptTokens), intVal(fm.TotalCompletionTokens), intVal(fm.TotalCachedTokens))
	}
	if fm.TotalCostUSD == nil || *fm.TotalCostUSD != 0.25 {
		t.Errorf("total_cost_usd = %v, want 0.25 (combined-only export unchanged)", fm.TotalCostUSD)
	}
	if _, ok := traj.Agent.Extra["reflect_cache_write_tokens"]; ok {
		t.Error("legacy export must not carry cache-write extra")
	}
}
