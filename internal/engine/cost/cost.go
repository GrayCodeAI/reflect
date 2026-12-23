package cost

import (
	"fmt"
	"strings"
	"sync"
)

type Cost struct {
	mu               sync.Mutex
	Model            string
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  int
	CacheWriteTokens int
	ThinkingTokens   int
	TotalCostUSD     float64
	// Unpriced means that some of the usage had no known price, so
	// TotalCostUSD isn't what it cost.
	Unpriced bool
}

// Snapshot is a race-free view of the accumulated session cost.
type Snapshot struct {
	Model            string
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  int
	CacheWriteTokens int
	ThinkingTokens   int
	TotalCostUSD     float64
	Unpriced         bool
}

// SetModel updates the model used for subsequent pricing calculations.
func (c *Cost) SetModel(model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Model = strings.TrimSpace(model)
}

// Snapshot returns a consistent view of all cost fields.
func (c *Cost) Snapshot() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Snapshot{
		Model:            c.Model,
		PromptTokens:     c.PromptTokens,
		CompletionTokens: c.CompletionTokens,
		CacheReadTokens:  c.CacheReadTokens,
		CacheWriteTokens: c.CacheWriteTokens,
		ThinkingTokens:   c.ThinkingTokens,
		TotalCostUSD:     c.TotalCostUSD,
		Unpriced:         c.Unpriced,
	}
}

func (c *Cost) Add(prompt, completion int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.addLocked(prompt, completion)
}

// AddForModel records usage against the concrete model selected by the provider
// engine. The model update and price lookup are atomic with the token/cost
// update, so a routed fallback cannot be billed using the requested model.
func (c *Cost) AddForModel(model string, prompt, completion int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if model = strings.TrimSpace(model); model != "" {
		c.Model = model
	}
	c.addLocked(prompt, completion)
}

func (c *Cost) addLocked(prompt, completion int) {
	c.PromptTokens += prompt
	c.CompletionTokens += completion
	inPrice, outPrice, known := pricing(c.Model)
	c.Unpriced = c.Unpriced || !known
	c.TotalCostUSD += float64(prompt)*inPrice/1_000_000 + float64(completion)*outPrice/1_000_000
}

// RecordCacheTokens increments the cache counters for reporting only. It
// deliberately does not change TotalCostUSD: Relay's PromptTokens is the
// total input count and already includes cache reads/writes, so charging
// again here would double-charge. Split pricing for the cached share is a
// separate decision; until then billed totals come solely from
// Add/AddForModel. Negative provider values are ignored per-field.
func (c *Cost) RecordCacheTokens(read, write int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if read > 0 {
		c.CacheReadTokens += read
	}
	if write > 0 {
		c.CacheWriteTokens += write
	}
}

// RecordThinkingTokens increments the thinking-token counter for reporting
// only (no cost change; thinking tokens are already inside the completion
// count AddForModel prices). Negative values are ignored.
func (c *Cost) RecordThinkingTokens(thinking int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if thinking > 0 {
		c.ThinkingTokens += thinking
	}
}

func (c *Cost) Total() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.TotalCostUSD
}

func (c *Cost) TotalUSD() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.TotalCostUSD
}

func (c *Cost) Summary() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := fmt.Sprintf("Tokens: %d in / %d out", c.PromptTokens, c.CompletionTokens)
	if c.CacheReadTokens > 0 || c.CacheWriteTokens > 0 {
		s += fmt.Sprintf(" | Cache: %d read / %d write", c.CacheReadTokens, c.CacheWriteTokens)
	}
	if c.ThinkingTokens > 0 {
		s += fmt.Sprintf(" | Thinking: %d", c.ThinkingTokens)
	}
	s += fmt.Sprintf(" | Cost: $%.4f | Model: %s", c.TotalCostUSD, c.Model)
	return s
}

// RestoreTokenCounts restores previously accumulated token counters on a
// newly mounted session (mirrors RestoreTotal for spend), so a resumed
// session keeps accumulating on top of its persisted totals instead of
// restarting from zero. Counters only: no charge is recomputed.
func (c *Cost) RestoreTokenCounts(prompt, completion, cacheRead, cacheWrite int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.PromptTokens = prompt
	c.CompletionTokens = completion
	c.CacheReadTokens = cacheRead
	c.CacheWriteTokens = cacheWrite
}

// RestoreTotal restores previously charged spend on a newly mounted session.
// Subsequent token charges use the currently selected model and prices.
func (c *Cost) RestoreTotal(usd float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.TotalCostUSD = usd
}
