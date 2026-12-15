package compact

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestToolResultPruneConfig_Validation(t *testing.T) {
	if _, err := (ToolResultPruneConfig{ThresholdChars: 100, HeadChars: 90, TailChars: 50}).Resolve(); err == nil {
		t.Fatal("expected error when head + marker + tail > threshold")
	}
	if _, err := (ToolResultPruneConfig{ThresholdChars: -5}).Resolve(); err == nil {
		t.Fatal("expected error on negative threshold")
	}
	cfg, err := DefaultToolResultPruneConfig().Resolve()
	if err != nil || cfg.ThresholdChars != 8192 {
		t.Fatalf("unexpected resolved default config: %+v err=%v", cfg, err)
	}
}

func TestPruneToolResultMessages_CodePointSafeAndIdempotent(t *testing.T) {
	// Include multi-byte runes ('🚀' = 4 bytes, 1 rune) across boundaries.
	big := strings.Repeat("a", 50) + strings.Repeat("🚀", 60) + strings.Repeat("z", 40)
	msgs := []types.RelayMessage{
		{Role: "user", Content: "build it"},
		{Role: "user", ToolResults: []types.ToolResult{
			{ToolUseID: "t1", Content: big},
			{ToolUseID: "t2", Content: "short ok"},
		}},
	}
	cfg := ToolResultPruneConfig{ThresholdChars: 120, HeadChars: 40, TailChars: 25}
	pruned, stats, err := PruneToolResultMessages(msgs, cfg)
	if err != nil {
		t.Fatalf("prune failed: %v", err)
	}
	if stats.PrunedResults != 1 || stats.RunesRemoved <= 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	got := pruned[1].ToolResults[0].Content
	if !utf8.ValidString(got) || !strings.Contains(got, DefaultPruneMarker) {
		t.Fatalf("expected valid UTF-8 with prune marker, got %q", got)
	}
	if !strings.HasPrefix(got, strings.Repeat("a", 40)) || !strings.HasSuffix(got, strings.Repeat("z", 25)) {
		t.Fatalf("expected preserved head and tail, got %q", got)
	}
	if pruned[1].ToolResults[1].Content != "short ok" {
		t.Fatalf("small result touched: %q", pruned[1].ToolResults[1].Content)
	}

	// Original caller slice was not mutated.
	if msgs[1].ToolResults[0].Content != big {
		t.Fatal("original message slice mutated")
	}

	// Second pass is idempotent no-op.
	again, stats2, err := PruneToolResultMessages(pruned, cfg)
	if err != nil || stats2.PrunedResults != 0 || len(again) != len(pruned) {
		t.Fatalf("second prune pass not idempotent: stats=%+v err=%v", stats2, err)
	}
}
