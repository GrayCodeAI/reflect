package engine

import (
	"context"
	"fmt"

	"github.com/GrayCodeAI/reflect/internal/engine/token"

	"github.com/GrayCodeAI/reflect/internal/engine/compact"

	"github.com/GrayCodeAI/reflect/internal/engine/ctxmgr"
	modelPkg "github.com/GrayCodeAI/reflect/internal/provider/routing"
)

const (
	// DefaultContextWindow is used when the model catalog has no context size.
	DefaultContextWindow = 128_000
	// DefaultAutoCompactThresholdPct matches Grok CLI default (85% of window).
	DefaultAutoCompactThresholdPct = 85
)

// ResolveModelContextWindow returns the effective context window for a model.
func ResolveModelContextWindow(model string, override int) int {
	if override > 0 {
		return override
	}
	if info, ok := modelPkg.Find(model); ok && info.ContextSize > 0 {
		return info.ContextSize
	}
	return DefaultContextWindow
}

// ContextWindowSize returns this session's context window (catalog or default).
func (s *Session) ContextWindowSize() int {
	if s == nil {
		return DefaultContextWindow
	}
	if w := s.ContextWindowCachedValue(); w > 0 {
		return w
	}
	model := ""
	if s.ChatLLM() != nil {
		model = s.ChatLLM().Model()
	}
	return ResolveModelContextWindow(model, 0)
}

// EnsureAutoCompactor initializes the compaction orchestrator from session settings.
func (s *Session) EnsureAutoCompactor() {
	if s == nil {
		return
	}
	p := s.Persistence()
	if p == nil {
		return
	}
	if p.AutoCompactor() != nil {
		p.AutoCompactor().Configure(s.compactConfig())
		return
	}
	p.SetAutoCompactor(NewAutoCompactor(s.compactConfig()))
}

func (s *Session) compactThresholdPct() int {
	pct := s.Persistence().AutoCompactThresholdPct()
	if pct <= 0 {
		pct = DefaultAutoCompactThresholdPct
	}
	if pct < 50 {
		pct = 50
	}
	if pct > 95 {
		pct = 95
	}
	return pct
}

func (s *Session) compactConfig() compact.CompactConfig {
	window := s.ContextWindowSize()
	pct := s.compactThresholdPct()
	target := window * pct / 100
	cfg := compact.DefaultCompactConfig()
	cfg.AutoEnabled = true
	cfg.ContextWindowSize = window
	cfg.MaxOutputTokens = 0
	cfg.AutoCompactBuffer = window - target
	if cfg.AutoCompactBuffer < 0 {
		cfg.AutoCompactBuffer = 0
	}
	return cfg
}

// refreshContextWindowCache updates cached window from the catalog when the model changes.
func (s *Session) refreshContextWindowCache() {
	if s == nil {
		return
	}
	s.SetContextWindowCached(0)
	model := ""
	if s.ChatLLM() != nil {
		model = s.ChatLLM().Model()
	}
	if info, ok := modelPkg.Find(model); ok && info.ContextSize > 0 {
		s.SetContextWindowCached(info.ContextSize)
	}
	s.resetPressureTracker()
	s.EnsureAutoCompactor()
}

// WillCompactBeforeTurn reports whether the next ManageContextBeforeTurn call will compact.
func (s *Session) WillCompactBeforeTurn() bool {
	if s == nil {
		return false
	}
	s.EnsureAutoCompactor()
	if s.Persistence().AutoCompactor().ShouldAutoCompact(s) {
		return true
	}
	// Read-only view: repeated per-turn reads must not deep-clone the whole
	// transcript (M15 — RawMessages was O(n) per read, O(n²) per session).
	if len(s.Persistence().RawMessagesView()) > maxContextMessages {
		return true
	}
	convTokens := s.effectiveTokenCount(s.Persistence().RawMessagesView())
	budget := ctxmgr.NewContextBudget(s.ContextWindowSize())
	return budget.ShouldCompact(convTokens)
}

// PruneOverBudgetToolResults shrinks oversized tool result middles via
// deterministic head/middle/tail pruning without dropping recent findings.
func (s *Session) PruneOverBudgetToolResults(_ context.Context) int {
	if s == nil || s.Persistence() == nil {
		return 0
	}
	msgs := s.Persistence().RawMessages()
	pruned, stats, err := compact.PruneToolResultMessages(msgs, compact.DefaultToolResultPruneConfig())
	if err != nil || stats.PrunedResults == 0 {
		return 0
	}
	s.Persistence().SetRawMessages(pruned)
	if j := s.Persistence().Journal(); j != nil {
		j.AppendContextInjected(fmt.Sprintf("pruned middle spans from %d over-budget tool result(s) (%d runes)", stats.PrunedResults, stats.RunesRemoved))
	}
	return stats.PrunedResults
}

// ManageContextBeforeTurn collapses noise, then compacts via the strategy registry when needed.
// Returns the compaction strategy name (if any) and whether messages were reduced.
func (s *Session) ManageContextBeforeTurn(ctx context.Context) (strategy string, compacted bool) {
	if s == nil {
		return "", false
	}
	s.Persistence().SetRawMessages(ctxmgr.CollapseRepeatedMessages(s.Persistence().RawMessages()))

	// Tier 1 (70% context budget): gently prune oversized tool-result middles
	// only once the conversation nears window limits so fresh large file reads
	// remain inline while normal headway exists.
	windowBeforeClear := s.ContextWindowSize()
	if windowBeforeClear > 0 {
		convTok := s.effectiveTokenCount(s.Persistence().RawMessagesView())
		if convTok >= int(float64(windowBeforeClear)*0.70) {
			s.PruneOverBudgetToolResults(ctx)
		}
	}
	s.OffloadOldestImages(ctx, DefaultMaxInlineImages)

	// Clear tier (0.8): replace old tool-result content with a placeholder before
	// compacting, so short-term overflow is reclaimed gently without a full
	// compaction. Only when clearing is insufficient does compaction run.
	s.ClearOldToolResults(ctx)

	s.EnsureAutoCompactor()
	if compactStrategy, ok := s.Persistence().AutoCompactor().AutoCompactIfNeeded(ctx, s); ok {
		return compactStrategy, true // recordCompaction emitted inside AutoCompactIfNeeded
	}

	if len(s.Persistence().RawMessagesView()) > maxContextMessages {
		before := token.EstimateTokens(s.Persistence().RawMessagesView())
		beforeMsgs := len(s.Persistence().RawMessagesView())
		s.smartCompact(ctx)
		s.lastCompactionMsgDelta = beforeMsgs - len(s.Persistence().RawMessagesView())
		s.lastCompactionSummary = "" // smartCompact may set it via the summary path
		s.recordCompaction("smart_message_cap", before, token.EstimateTokens(s.Persistence().RawMessagesView()), false)
		return "smart_message_cap", true
	}

	convTokens := s.effectiveTokenCount(s.Persistence().RawMessagesView())
	window := s.ContextWindowSize()
	budget := ctxmgr.NewContextBudget(window)
	if budget.ShouldCompact(convTokens) {
		before := token.EstimateTokens(s.Persistence().RawMessagesView())
		beforeMsgs := len(s.Persistence().RawMessagesView())
		s.smartCompact(ctx)
		s.lastCompactionMsgDelta = beforeMsgs - len(s.Persistence().RawMessagesView())
		s.lastCompactionSummary = ""
		s.recordCompaction("smart_budget", before, token.EstimateTokens(s.Persistence().RawMessagesView()), false)
		return "smart_budget", true
	}

	return "", false
}

// CompactConversation runs compaction immediately (for /compact). Uses the full strategy chain.
func (s *Session) CompactConversation(ctx context.Context) (strategy string, tokensBefore, tokensAfter int, err error) {
	if s == nil {
		return "", 0, 0, fmt.Errorf("no session")
	}
	// Capture a lifeboat before mutating the message list (see
	// internal/session lifeboat) — best-effort, never blocks compaction.
	_, _ = s.SaveLifeboat()
	s.Persistence().SetRawMessages(ctxmgr.CollapseRepeatedMessages(s.Persistence().RawMessages()))
	s.EnsureAutoCompactor()
	beforeMsgs := len(s.Persistence().RawMessages())
	tokensBefore = token.EstimateTokens(s.Persistence().RawMessages())
	strategy, err = s.Persistence().AutoCompactor().RunCompaction(ctx, s)
	if err != nil {
		s.smartCompact(ctx)
		strategy = "smart_fallback"
	}
	tokensAfter = token.EstimateTokens(s.Persistence().RawMessages())
	s.lastCompactionMsgDelta = beforeMsgs - len(s.Persistence().RawMessages())
	s.recordCompaction(strategy, tokensBefore, tokensAfter, true)
	return strategy, tokensBefore, tokensAfter, nil
}

// ShouldCompactByBudget reports whether conversation tokens exceed the configured % of window.
func (s *Session) ShouldCompactByBudget() bool {
	window := s.ContextWindowSize()
	conv := s.effectiveTokenCount(s.Persistence().RawMessagesView())
	return conv >= window*s.compactThresholdPct()/100
}
