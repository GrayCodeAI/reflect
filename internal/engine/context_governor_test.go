package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/compact"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestResolveModelContextWindow_Fallback(t *testing.T) {
	if got := ResolveModelContextWindow("unknown-model-xyz", 0); got != DefaultContextWindow {
		t.Fatalf("expected default %d, got %d", DefaultContextWindow, got)
	}
	if got := ResolveModelContextWindow("any", 64_000); got != 64_000 {
		t.Fatalf("expected override 64000, got %d", got)
	}
}

func TestSession_compactConfig_ThresholdPct(t *testing.T) {
	s := NewSession("", "test-model", "sys", nil)
	s.Persistence().SetAutoCompactThresholdPct(85)
	s.Persistence().SetContextWindowCached(100_000)
	cfg := s.compactConfig()
	// Compaction triggers at 85% of a 100k window → 85k tokens.
	want := 85_000
	got := cfg.ContextWindowSize - cfg.AutoCompactBuffer - cfg.MaxOutputTokens
	if got != want {
		t.Fatalf("compact trigger at %d tokens, want %d", got, want)
	}
}

func TestMaybeSpillToolOutput_SmallUnchanged(t *testing.T) {
	in := "hello"
	if got := maybeSpillToolOutput(in, "Read", "id1"); got != in {
		t.Fatalf("expected unchanged small output, got %q", got)
	}
}

func TestMaybeSpillToolOutput_LargeSpills(t *testing.T) {
	t.Setenv("REFLECT_CACHE_DIR", t.TempDir())
	in := strings.Repeat("x", toolOutputSpillMinChars+100)
	got := maybeSpillToolOutput(in, "Bash", "call-1")
	if !strings.Contains(got, "/scratch/") {
		t.Fatalf("expected spill path in output, got %q", got[:200])
	}
	if strings.Contains(got, strings.Repeat("x", toolOutputSpillMinChars)) {
		t.Fatal("expected full payload not inlined after spill")
	}
}

func TestManageContextBeforeTurn_CollapseOnly(t *testing.T) {
	s := NewSession("", "test-model", "sys", nil)
	s.Persistence().SetRawMessages([]types.RelayMessage{
		{Role: "user", ToolResults: []types.ToolResult{{Content: "err", IsError: true}}},
		{Role: "user", ToolResults: []types.ToolResult{{Content: "err", IsError: true}}},
	})
	_, compacted := s.ManageContextBeforeTurn(context.Background())
	if compacted {
		t.Fatal("expected no compaction for tiny history")
	}
}

func TestManageContextBeforeTurn_PrunesOnlyNearWindow(t *testing.T) {
	// Under 70% of window: large tool results remain inline.
	sUnder := NewSession("", "test-model", "sys", nil)
	sUnder.SetContextWindowCached(128_000)
	large := strings.Repeat("a", 20_000)
	sUnder.Persistence().SetRawMessages([]types.RelayMessage{
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "t1", Content: large}}},
	})
	sUnder.ManageContextBeforeTurn(context.Background())
	gotUnder := sUnder.Persistence().RawMessagesView()[0].ToolResults[0].Content
	if len(gotUnder) != len(large) {
		t.Fatalf("under-budget large tool result was truncated: len=%d want=%d", len(gotUnder), len(large))
	}

	// Between 70% and 80% of window: Tier 1 prunes the middle deterministically.
	sOver := NewSession("", "test-model", "sys", nil)
	sOver.SetContextWindowCached(16_000)
	huge := strings.Repeat("b", 46_000)
	sOver.Persistence().SetRawMessages([]types.RelayMessage{
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "t1", Content: huge}}},
	})
	sOver.ManageContextBeforeTurn(context.Background())
	gotOver := sOver.Persistence().RawMessagesView()[0].ToolResults[0].Content
	if !strings.Contains(gotOver, compact.DefaultPruneMarker) {
		t.Fatalf("near-window oversized tool result was not pruned: len=%d", len(gotOver))
	}
}
