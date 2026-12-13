package engine

import (
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/cost"

	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/usage"
)

func TestStreamUsageLedgerRecordsDoneOnlyUsage(t *testing.T) {
	var ledger streamUsageLedger
	terminal := &types.RelayUsage{PromptTokens: 13, CompletionTokens: 7, TotalTokens: 20}

	if !ledger.shouldRecord(terminal, true) {
		t.Fatal("done-only usage was dropped")
	}
}

func TestStreamUsageLedgerDoesNotDoubleCountRepeatedDoneUsage(t *testing.T) {
	var ledger streamUsageLedger
	usage := &types.RelayUsage{PromptTokens: 13, CompletionTokens: 7, TotalTokens: 20, CacheReadTokens: 4}

	if !ledger.shouldRecord(usage, false) {
		t.Fatal("usage event was dropped")
	}
	if ledger.shouldRecord(cloneStreamUsage(usage), true) {
		t.Fatal("identical terminal usage would be double-counted")
	}
}

func TestStreamUsageLedgerPreservesDistinctContinuationUsage(t *testing.T) {
	var ledger streamUsageLedger
	first := &types.RelayUsage{PromptTokens: 13, CompletionTokens: 7, TotalTokens: 20}
	second := &types.RelayUsage{PromptTokens: 20, CompletionTokens: 5, TotalTokens: 25}

	if !ledger.shouldRecord(first, false) || !ledger.shouldRecord(second, false) {
		t.Fatal("distinct continuation usage was dropped")
	}
	if ledger.shouldRecord(cloneStreamUsage(second), true) {
		t.Fatal("terminal repeat of the last continuation usage would be double-counted")
	}
}

func TestUpdateResolvedRoutePreservesMissingFields(t *testing.T) {
	provider, model, changed := updateResolvedRoute("openai", "openai/gpt-5", &types.ResolvedRoute{Model: "openai/gpt-5-mini"})
	if !changed || provider != "openai" || model != "openai/gpt-5-mini" {
		t.Fatalf("resolved route = %q/%q changed=%v", provider, model, changed)
	}
}

func TestRecordStreamUsageAttributesResolvedRoute(t *testing.T) {
	const (
		resolvedProvider = "openai"
		resolvedModel    = "openai/fallback-test-model"
	)
	cost.RegisterLivePricing(resolvedModel, 2, 4)
	sess := NewSessionWithClient(NewMockClientForTest(), "anthropic", "anthropic/requested-test-model", "", nil, true)
	ch := make(chan StreamEvent, 1)

	sess.recordStreamUsage(ch, &types.RelayUsage{PromptTokens: 1_000_000, CompletionTokens: 1_000_000}, resolvedProvider, resolvedModel, "test", time.Now(), false)

	if sess.Cost.Model != resolvedModel {
		t.Fatalf("cost model = %q, want resolved model %q", sess.Cost.Model, resolvedModel)
	}
	if got := sess.Cost.Total(); got != 6 {
		t.Fatalf("resolved-route cost = %v, want 6", got)
	}
	event := <-ch
	if event.Usage == nil || event.Usage.Provider != resolvedProvider || event.Usage.Model != resolvedModel {
		t.Fatalf("usage event lost resolved route: %+v", event.Usage)
	}
	tracker := sess.currentUsageTracker()
	if tracker == nil || tracker.GetUsage().SessionTokens != 2_000_000 {
		t.Fatalf("Shrike tracker did not receive deduplicated stream usage")
	}
}

func TestRecordStreamUsageReturnsCostDelta(t *testing.T) {
	const resolvedModel = "openai/return-delta-model"
	cost.RegisterLivePricing(resolvedModel, 2, 4)
	sess := NewSessionWithClient(NewMockClientForTest(), "anthropic", "anthropic/requested-test-model", "", nil, true)
	ch := make(chan StreamEvent, 8)

	// 1M input ($2) + 1M output ($4) = $6 delta.
	got := sess.recordStreamUsage(ch, &types.RelayUsage{PromptTokens: 1_000_000, CompletionTokens: 1_000_000}, "openai", resolvedModel, "test", time.Now(), false)
	if got != 6 {
		t.Fatalf("recordStreamUsage delta = %v, want 6", got)
	}
	// A second request returns its own delta, not the running total.
	got = sess.recordStreamUsage(ch, &types.RelayUsage{PromptTokens: 500_000, CompletionTokens: 250_000}, "openai", resolvedModel, "test", time.Now(), false)
	if got != 2 {
		t.Fatalf("second recordStreamUsage delta = %v, want 2 (1 + 1)", got)
	}
	if total := sess.Cost.Total(); total != 8 {
		t.Fatalf("session total = %v, want 8 (deltas summed upstream by the caller)", total)
	}
	if got := sess.recordStreamUsage(ch, nil, "openai", resolvedModel, "test", time.Now(), false); got != 0 {
		t.Fatalf("nil usage delta = %v, want 0", got)
	}
	if got := sess.recordStreamUsage(ch, &types.RelayUsage{}, "openai", resolvedModel, "test", time.Now(), false); got != 0 {
		t.Fatalf("empty usage delta = %v, want 0", got)
	}
}

func TestRecordStreamUsagePreservesCacheTokens(t *testing.T) {
	sess := NewSessionWithClient(NewMockClientForTest(), "anthropic", "anthropic/cache-test-model", "", nil, true)
	ch := make(chan StreamEvent, 1)
	sess.recordStreamUsage(ch, &types.RelayUsage{
		CacheReadTokens:     120,
		CacheCreationTokens: 30,
	}, "anthropic", "anthropic/cache-test-model", "test", time.Now(), false)
	event := <-ch
	if event.Usage == nil || event.Usage.CacheReadTokens != 120 || event.Usage.CacheWriteTokens != 30 {
		t.Fatalf("cache token counts lost: %+v", event.Usage)
	}
	snap := sess.CostValue().Snapshot()
	if snap.CacheReadTokens != 120 || snap.CacheWriteTokens != 30 {
		t.Fatalf("cost snapshot cache counters = %d/%d, want 120/30", snap.CacheReadTokens, snap.CacheWriteTokens)
	}
}

// TestRecordStreamUsageCacheCountersDoNotChangeCost is the additive-only
// proof: identical prompt/completion usage with and without cache/thinking
// splits must bill identically (Relay PromptTokens already includes cache),
// while the snapshot counters pick the splits up for reporting.
func TestRecordStreamUsageCacheCountersDoNotChangeCost(t *testing.T) {
	const model = "openai/counters-only-model"
	cost.RegisterLivePricing(model, 2, 4)

	plain := NewSessionWithClient(NewMockClientForTest(), "openai", model, "", nil, true)
	withSplits := NewSessionWithClient(NewMockClientForTest(), "openai", model, "", nil, true)
	chPlain := make(chan StreamEvent, 1)
	chSplits := make(chan StreamEvent, 1)

	plainDelta := plain.recordStreamUsage(chPlain, &types.RelayUsage{
		PromptTokens: 1_000_000, CompletionTokens: 500_000,
	}, "openai", model, "test", time.Now(), false)
	splitDelta := withSplits.recordStreamUsage(chSplits, &types.RelayUsage{
		PromptTokens: 1_000_000, CompletionTokens: 500_000,
		CacheReadTokens: 800_000, CacheCreationTokens: 100_000, ThinkingTokens: 50_000,
	}, "openai", model, "test", time.Now(), false)

	if plainDelta != splitDelta || plain.Cost.Total() != withSplits.Cost.Total() {
		t.Fatalf("cache/thinking changed cost: plain delta %v total %v, split delta %v total %v",
			plainDelta, plain.Cost.Total(), splitDelta, withSplits.Cost.Total())
	}
	snap := withSplits.CostValue().Snapshot()
	if snap.CacheReadTokens != 800_000 || snap.CacheWriteTokens != 100_000 || snap.ThinkingTokens != 50_000 {
		t.Fatalf("snapshot splits = read %d write %d thinking %d, want 800000/100000/50000",
			snap.CacheReadTokens, snap.CacheWriteTokens, snap.ThinkingTokens)
	}
	if plainSnap := plain.CostValue().Snapshot(); plainSnap.CacheReadTokens != 0 || plainSnap.CacheWriteTokens != 0 || plainSnap.ThinkingTokens != 0 {
		t.Fatalf("plain snapshot gained splits: %+v", plainSnap)
	}
}

// TestRecordStreamUsageWritesCacheThinkingAndSessionToLedger drives the
// choke point and reads the live usage ledger back: cache-read/write,
// reasoning, and the session persist id must all be recorded.
func TestRecordStreamUsageWritesCacheThinkingAndSessionToLedger(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	const model = "acme/ledger-splits-model"
	cost.RegisterLivePricing(model, 2, 4)
	sess := NewSessionWithClient(NewMockClientForTest(), "acme", model, "", nil, true)
	sess.SetPersistID("ses-ledger-1")
	ch := make(chan StreamEvent, 1)

	delta := sess.recordStreamUsage(ch, &types.RelayUsage{
		PromptTokens: 1_000_000, CompletionTokens: 500_000,
		CacheReadTokens: 800_000, CacheCreationTokens: 100_000, ThinkingTokens: 50_000,
	}, "acme", model, "code", time.Now(), false)
	<-ch

	records, err := usage.Read()
	if err != nil {
		t.Fatalf("usage.Read: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("ledger has %d records, want 1: %+v", len(records), records)
	}
	r := records[0]
	if r.CacheReadTokens != 800_000 || r.CacheWriteTokens != 100_000 || r.ReasoningTokens != 50_000 {
		t.Errorf("ledger splits = read %d write %d reasoning %d, want 800000/100000/50000",
			r.CacheReadTokens, r.CacheWriteTokens, r.ReasoningTokens)
	}
	if r.SessionID != "ses-ledger-1" {
		t.Errorf("ledger session id = %q, want ses-ledger-1", r.SessionID)
	}
	if r.InputTokens != 1_000_000 || r.OutputTokens != 500_000 {
		t.Errorf("ledger tokens = %d/%d, want 1000000/500000", r.InputTokens, r.OutputTokens)
	}
	if r.TotalCost != delta {
		t.Errorf("ledger cost = %v, want recordStreamUsage delta %v", r.TotalCost, delta)
	}
}
