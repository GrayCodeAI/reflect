package engine

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/cost"
	"github.com/GrayCodeAI/reflect/internal/tool"

	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/usage"
)

// A request is one entry, however its provider reports the usage.
func TestStreamUsageLedger(t *testing.T) {
	type report struct {
		prompt, completion, cached int
		terminal                   bool
	}
	for name, test := range map[string]struct {
		reports, want []report
	}{
		"with the last event":            {[]report{{13, 7, 0, true}}, []report{{13, 7, 0, false}}},
		"repeated with the last event":   {[]report{{13, 7, 4, false}, {13, 7, 4, true}}, []report{{13, 7, 4, false}}},
		"in two parts, as from Claude":   {[]report{{13, 0, 4, false}, {0, 7, 0, false}}, []report{{13, 7, 4, false}}},
		"two parts, then nothing new":    {[]report{{13, 0, 4, false}, {0, 7, 0, false}, {0, 7, 0, true}}, []report{{13, 7, 4, false}}},
		"broken off after the first":     {[]report{{13, 0, 4, false}}, []report{{13, 0, 4, false}}},
		"output alone":                   {[]report{{0, 7, 0, false}}, []report{{0, 7, 0, false}}},
		"continued":                      {[]report{{13, 7, 0, false}, {20, 5, 0, false}, {20, 5, 0, true}}, []report{{13, 7, 0, false}, {20, 5, 0, false}}},
		"continued, in two parts":        {[]report{{13, 0, 4, false}, {0, 7, 0, false}, {20, 0, 9, false}, {0, 5, 0, false}}, []report{{13, 7, 4, false}, {20, 5, 9, false}}},
		"continued after breaking off":   {[]report{{13, 0, 0, false}, {20, 0, 0, false}, {0, 5, 0, false}}, []report{{13, 0, 0, false}, {20, 5, 0, false}}},
		"continued with the same number": {[]report{{13, 7, 0, false}, {13, 7, 0, false}}, []report{{13, 7, 0, false}, {13, 7, 0, false}}},
	} {
		var ledger streamUsageLedger
		var got []report
		note := func(requests []*types.RelayUsage) {
			for _, r := range requests {
				got = append(got, report{r.PromptTokens, r.CompletionTokens, r.CacheReadTokens, false})
			}
		}
		note(ledger.add(nil, false))
		for _, r := range test.reports {
			note(ledger.add(&types.RelayUsage{PromptTokens: r.prompt, CompletionTokens: r.completion, CacheReadTokens: r.cached}, r.terminal))
		}
		note(ledger.rest())
		note(ledger.rest())
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: got %v, want %v", name, got, test.want)
		}
	}
}

// reportingClient answers with the given events. Without a "done" event its
// stream stays open until the request is cancelled.
type reportingClient struct {
	events []types.RelayStreamEvent
}

func (c reportingClient) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	return mockTextResponse("Noted."), nil
}

func (c reportingClient) StreamChatContinue(ctx context.Context, _ []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	ch := make(chan types.RelayStreamEvent)
	go func() {
		defer close(ch)
		for _, ev := range c.events {
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
		if last := c.events[len(c.events)-1].Type; last != "done" && last != "error" {
			<-ctx.Done()
		}
	}()
	return &types.StreamResult{Events: ch}, nil
}

// Claude reports the prompt when an answer starts and the output when it ends.
// That is one request: in the ledger, for hosts and for a limit on tokens.
func TestAnAnswerIsBilledOnce(t *testing.T) {
	const model = "acme/two-reports"
	cost.RegisterLivePricing(model, 10, 100)
	start := types.RelayStreamEvent{Type: "usage", Usage: &types.RelayUsage{PromptTokens: 1000, CacheReadTokens: 400}}
	text := types.RelayStreamEvent{Type: "content", Content: "The parser is fine."}
	end := types.RelayStreamEvent{Type: "usage", Usage: &types.RelayUsage{CompletionTokens: 50, ThinkingTokens: 20}}
	done := types.RelayStreamEvent{Type: "done", StopReason: "end_turn"}
	failed := types.RelayStreamEvent{Type: "error", Error: "the provider went away"}

	for name, test := range map[string]struct {
		events []types.RelayStreamEvent
		cancel bool
		want   []usage.Record
	}{
		"complete":   {events: []types.RelayStreamEvent{start, text, end, done}, want: []usage.Record{{InputTokens: 1000, OutputTokens: 50, CacheReadTokens: 400, ReasoningTokens: 20}}},
		"broken off": {events: []types.RelayStreamEvent{start, text, failed}, want: []usage.Record{{InputTokens: 1000, CacheReadTokens: 400}}},
		"cancelled":  {events: []types.RelayStreamEvent{start, text}, cancel: true, want: []usage.Record{{InputTokens: 1000, CacheReadTokens: 400}}},
		"continued": {events: []types.RelayStreamEvent{start, text, end, start, text, end, done}, want: []usage.Record{
			{InputTokens: 1000, OutputTokens: 50, CacheReadTokens: 400, ReasoningTokens: 20}, {InputTokens: 1000, OutputTokens: 50, CacheReadTokens: 400, ReasoningTokens: 20},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			s := NewSessionWithClient(reportingClient{test.events}, "acme", model, "", tool.NewRegistry(), false)
			s.SetUsageLimits(UsageLimits{TokenBudget: 1_000_000})
			s.AddUser("look at the parser")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			events, err := s.Stream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			reported, tokens := 0, 0
			for ev := range events {
				if ev.Type == "content" && test.cancel {
					cancel()
				}
				if ev.Usage != nil {
					reported++
					tokens += ev.Usage.PromptTokens + ev.Usage.CompletionTokens
				}
			}
			records, err := usage.Read()
			if err != nil {
				t.Fatal(err)
			}
			wantTokens, wantCost := 0, 0.0
			for i, want := range test.want {
				wantTokens += want.InputTokens + want.OutputTokens
				wantCost += (float64(want.InputTokens)*10 + float64(want.OutputTokens)*100) / 1e6
				if i >= len(records) {
					continue
				}
				got := records[i]
				if got.InputTokens != want.InputTokens || got.OutputTokens != want.OutputTokens || got.CacheReadTokens != want.CacheReadTokens || got.ReasoningTokens != want.ReasoningTokens {
					t.Errorf("record %d: got %+v, want %+v", i, got, want)
				}
			}
			if len(records) != len(test.want) || reported != len(test.want) || tokens != wantTokens {
				t.Errorf("%d records and %d events with %d tokens, want %d with %d", len(records), reported, tokens, len(test.want), wantTokens)
			}
			if got := s.CostValue().TotalUSD(); math.Abs(got-wantCost) > 1e-9 {
				t.Errorf("cost %v, want %v", got, wantCost)
			}
			if got := s.UsageBudget().Snapshot().TokensUsed; (name == "complete" || name == "continued") && got != wantTokens {
				t.Errorf("the limit counted %d tokens, want %d", got, wantTokens)
			}
		})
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
