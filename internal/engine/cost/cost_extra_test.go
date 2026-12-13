package cost

import (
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

func TestCost_RecordCacheTokensCountersOnly(t *testing.T) {
	c := &Cost{Model: "gpt-4"}
	c.Add(1000, 500)
	before := c.Total()
	c.RecordCacheTokens(800, 100)
	if c.CacheReadTokens != 800 {
		t.Errorf("CacheReadTokens = %d, want 800", c.CacheReadTokens)
	}
	if c.CacheWriteTokens != 100 {
		t.Errorf("CacheWriteTokens = %d, want 100", c.CacheWriteTokens)
	}
	// Relay PromptTokens already includes cache tokens, so recording the
	// cache split must not charge again.
	if got := c.Total(); got != before {
		t.Errorf("RecordCacheTokens changed total: before %v, after %v", before, got)
	}
	snap := c.Snapshot()
	if snap.CacheReadTokens != 800 || snap.CacheWriteTokens != 100 {
		t.Errorf("snapshot cache = %d/%d, want 800/100", snap.CacheReadTokens, snap.CacheWriteTokens)
	}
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

func TestCost_RecordCacheTokensIgnoresNegatives(t *testing.T) {
	c := &Cost{}
	c.RecordCacheTokens(-10, 5)
	c.RecordCacheTokens(7, -1)
	if c.CacheReadTokens != 7 || c.CacheWriteTokens != 5 {
		t.Errorf("cache = %d/%d, want 7/5 (negatives ignored)", c.CacheReadTokens, c.CacheWriteTokens)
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
