package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/attachment"
	"github.com/GrayCodeAI/reflect/internal/types"
	relayengine "github.com/GrayCodeAI/relay-go/engine"
)

func TestSessionPressureTracker_ProviderSampleAndCompactionDelta(t *testing.T) {
	sess := NewSession("openai", "gpt-5", "sys", nil)
	sess.SetContextWindowCached(100_000)
	largeMsgs := []types.RelayMessage{{Role: "user", Content: strings.Repeat("word ", 5000)}}
	sess.Persistence().SetRawMessages(largeMsgs)

	sess.recordPressureSample(&types.RelayUsage{
		PromptTokens:        80_000,
		CompletionTokens:    10_000,
		CacheReadTokens:     5_000,
		CacheCreationTokens: 0,
	})
	if got := sess.effectiveTokenCount(largeMsgs); got != 85_000 {
		t.Fatalf("effectiveTokenCount = %d, want 85000 (uncached+cacheRead)", got)
	}

	// Simulate compaction trimming transcript down to a short summary.
	compactedMsgs := []types.RelayMessage{{Role: "user", Content: "summary"}}
	sess.Persistence().SetRawMessages(compactedMsgs)
	sess.adjustPressureDelta(-4000)
	if got := sess.effectiveTokenCount(compactedMsgs); got >= 85_000 {
		t.Fatalf("post-compaction effectiveTokenCount = %d, want < 85000", got)
	}
}

func TestIsContextOverflowAndErrorChain(t *testing.T) {
	if !isContextOverflow(&relayengine.Error{Code: relayengine.ErrorContextExceeded, Message: "too large"}) {
		t.Fatal("expected relay Engine ErrorContextExceeded to trigger overflow")
	}
	wrapped := fmt.Errorf("turn failed: %w", errors.New("upstream rate limited"))
	chain := formatStreamErrorChain(wrapped)
	if !strings.Contains(chain, "turn failed") || !strings.Contains(chain, "upstream rate limited") {
		t.Fatalf("unexpected error chain: %q", chain)
	}
}

func TestOffloadExcessImagesWithBudget_ByteCap(t *testing.T) {
	store := attachment.NewReusableFSStore(t.TempDir())
	img1 := testPNGDataURL(t, 2, 2)
	img2 := testPNGDataURL(t, 3, 3)
	msgs := []types.RelayMessage{
		{Role: "user", Content: "a", Images: []string{img1}},
		{Role: "user", Content: "b", Images: []string{img2}},
	}
	// Tight byte cap forces offloading oldest image even though maxImages=8 allows both.
	updated, res := offloadExcessImagesWithBudget(context.Background(), msgs, store, 8, 90)
	if res.OffloadedCount < 1 {
		t.Fatalf("expected byte budget offload >= 1, got %+v", res)
	}
	if len(updated[0].Images) != 0 {
		t.Fatalf("expected oldest image offloaded, remaining=%d", len(updated[0].Images))
	}
}
