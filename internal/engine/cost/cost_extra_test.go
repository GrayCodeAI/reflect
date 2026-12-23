package cost

import (
	"math"
	"strings"
	"sync"
	"testing"
)

func TestCost_SnapshotConcurrentWithUpdates(t *testing.T) {
	c := &Cost{}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				c.Add(10, 5)
				c.SetModel("")
			}
		}()
	}
	for i := 0; i < 20; i++ {
		snapshot := c.Snapshot()
		if snapshot.PromptTokens < snapshot.CompletionTokens {
			t.Fatalf("snapshot has invalid token totals: %+v", snapshot)
		}
	}
	wg.Wait()
	if got := c.Snapshot().PromptTokens; got != 4*10*10 {
		t.Fatalf("PromptTokens = %d, want %d", got, 4*10*10)
	}
}

func TestCost_Add(t *testing.T) {
	c := &Cost{}
	c.Add(100, 50)
	if c.PromptTokens != 100 {
		t.Errorf("PromptTokens = %d, want 100", c.PromptTokens)
	}
	if c.CompletionTokens != 50 {
		t.Errorf("CompletionTokens = %d, want 50", c.CompletionTokens)
	}
}

func TestCost_AddForModel(t *testing.T) {
	c := &Cost{}
	c.AddForModel("gpt-4", 100, 50)
	if c.Model != "gpt-4" {
		t.Errorf("Model = %q, want %q", c.Model, "gpt-4")
	}
	if c.PromptTokens != 100 {
		t.Errorf("PromptTokens = %d, want 100", c.PromptTokens)
	}
}

func TestCost_AddForModel_EmptyModel(t *testing.T) {
	c := &Cost{Model: "existing-model"}
	c.AddForModel("", 100, 50)
	// Model should not change when empty
	if c.Model != "existing-model" {
		t.Errorf("Model = %q, want %q", c.Model, "existing-model")
	}
}

func TestCost_AddForModel_WhitespaceModel(t *testing.T) {
	c := &Cost{Model: "existing-model"}
	c.AddForModel("  ", 100, 50)
	// Model should not change when whitespace
	if c.Model != "existing-model" {
		t.Errorf("Model = %q, want %q", c.Model, "existing-model")
	}
}

func TestCost_AddRequestPricesTheCache(t *testing.T) {
	const million = 1_000_000
	for _, tc := range []struct {
		model                             string
		prompt, completion, read, written int
		tokens                            int
		usd                               float64
	}{
		{"claude-opus-5-6", million, 0, 0, 0, million, 4},
		{"claude-opus-5-6", million, 0, million, 0, million, 0.2},
		{"anthropic/claude-sonnet-5.6", million, 0, million, 0, million, 0.2},
		{"us.anthropic.claude-fable-5-2-v1:0", million, 0, million, 0, million, 0.1},
		{"claude-haiku-4-5", million, 0, million, 0, million, 0.4},
		{"claude-opus-5", million, million, 0, million, million, 5 + 20},
		{"claude-opus-5", 4 * million, 0, 2 * million, million, 4 * million, 4 + 0.8 + 5},
		// The provider counted only the input that was not cached.
		{"claude-opus-5", million, 0, 2 * million, million, 4 * million, 4 + 0.8 + 5},
		// The discount isn't known.
		{"gpt-4", million, 0, million, 0, million, 4},
		{"gpt-4", million, 0, -5, -5, million, 4},
	} {
		RegisterLivePricing(tc.model, 4, 20)
		c := &Cost{}
		c.AddRequest(tc.model, tc.prompt, tc.completion, tc.read, tc.written)
		if got := c.Total(); math.Abs(got-tc.usd) > 1e-9 {
			t.Errorf("%+v costs $%v", tc, got)
		}
		snap := c.Snapshot()
		if snap.PromptTokens != tc.tokens || snap.CacheReadTokens != max(0, tc.read) || snap.CacheWriteTokens != max(0, tc.written) {
			t.Errorf("%+v is counted as %+v", tc, snap)
		}
	}
	c := &Cost{}
	c.AddRequest("gpt-4", 1000, 0, 800, 100)
	if !strings.Contains(c.Summary(), "Cache: 800 read / 100 write") {
		t.Errorf("Summary should contain cache info, got %q", c.Summary())
	}
}

func TestCost_RecordThinkingTokensCountersOnly(t *testing.T) {
	c := &Cost{Model: "gpt-4"}
	c.Add(100, 50)
	before := c.Total()
	c.RecordThinkingTokens(40)
	c.RecordThinkingTokens(-5)
	if c.ThinkingTokens != 40 {
		t.Errorf("ThinkingTokens = %d, want 40 (negative ignored)", c.ThinkingTokens)
	}
	if got := c.Total(); got != before {
		t.Errorf("RecordThinkingTokens changed total: before %v, after %v", before, got)
	}
	if got := c.Snapshot().ThinkingTokens; got != 40 {
		t.Errorf("snapshot ThinkingTokens = %d, want 40", got)
	}
	if !strings.Contains(c.Summary(), "Thinking: 40") {
		t.Errorf("Summary should contain thinking info, got %q", c.Summary())
	}
}

func TestCost_Total(t *testing.T) {
	c := &Cost{TotalCostUSD: 1.50}
	if c.Total() != 1.50 {
		t.Errorf("Total() = %f, want %f", c.Total(), 1.50)
	}
}

func TestCost_TotalUSD(t *testing.T) {
	c := &Cost{TotalCostUSD: 2.50}
	if c.TotalUSD() != 2.50 {
		t.Errorf("TotalUSD() = %f, want %f", c.TotalUSD(), 2.50)
	}
}

func TestCost_Summary(t *testing.T) {
	c := &Cost{
		PromptTokens:     100,
		CompletionTokens: 50,
		CacheReadTokens:  10,
		CacheWriteTokens: 5,
		TotalCostUSD:     0.0015,
		Model:            "gpt-4",
	}
	summary := c.Summary()
	if !strings.Contains(summary, "100 in / 50 out") {
		t.Errorf("Summary should contain token counts, got %q", summary)
	}
	if !strings.Contains(summary, "Cache: 10 read / 5 write") {
		t.Errorf("Summary should contain cache info, got %q", summary)
	}
	if !strings.Contains(summary, "$0.0015") {
		t.Errorf("Summary should contain cost, got %q", summary)
	}
	if !strings.Contains(summary, "gpt-4") {
		t.Errorf("Summary should contain model, got %q", summary)
	}
}

func TestCost_Summary_NoCache(t *testing.T) {
	c := &Cost{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalCostUSD:     0.0015,
		Model:            "gpt-4",
	}
	summary := c.Summary()
	if strings.Contains(summary, "Cache:") {
		t.Errorf("Summary should not contain cache info, got %q", summary)
	}
}

func TestCost_AddMultiple(t *testing.T) {
	c := &Cost{Model: "gpt-4"}
	c.Add(100, 50)
	c.Add(200, 100)
	if c.PromptTokens != 300 {
		t.Errorf("PromptTokens = %d, want 300", c.PromptTokens)
	}
	if c.CompletionTokens != 150 {
		t.Errorf("CompletionTokens = %d, want 150", c.CompletionTokens)
	}
}

func TestCost_SummaryHidesAGuess(t *testing.T) {
	c := &Cost{}
	RegisterLivePricing("priced-model", 1, 1)
	if usd, known := c.AddRequest("priced-model", 1_000_000, 0, 0, 0); usd != 1 || !known {
		t.Errorf("known price: $%v, %v", usd, known)
	}
	if !strings.Contains(c.Summary(), "Cost: $1.0000 |") {
		t.Errorf("summary with a known price: %q", c.Summary())
	}
	if usd, known := c.AddRequest("some-local-model", 1000, 0, 0, 0); usd <= 0 || known {
		t.Errorf("unknown price: $%v, %v; limits need an estimate", usd, known)
	}
	if !strings.Contains(c.Summary(), "Cost: unknown") {
		t.Errorf("summary after a model without a price: %q", c.Summary())
	}
	resumed := &Cost{Model: c.Model}
	resumed.Restore(c.Snapshot())
	if resumed.Snapshot() != c.Snapshot() {
		t.Errorf("resumed: %+v, want %+v", resumed.Snapshot(), c.Snapshot())
	}
}
