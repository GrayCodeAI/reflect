package engine

import (
	"context"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/token"

	"github.com/GrayCodeAI/reflect/internal/engine/compact"

	"github.com/GrayCodeAI/reflect/internal/relevanceprune"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// RelevancePruneStrategy prunes context by relevance: it scores older messages
// against the most recent user turn, keeps the highest-relevance groups up to a
// token budget, and always preserves the recent tail plus tool calls and errors.
// It slots into the compaction registry as a deterministic alternative to the
// LLM-summary (smart) and boundary-truncation strategies, and degrades to
// truncation when it cannot reduce the transcript. Port of OpenClaude's
// relevance-based context pruning.
type RelevancePruneStrategy struct {
	// TargetTokens is the budget to fit the kept history under. Zero means the
	// package default (5000).
	TargetTokens int
}

func (s *RelevancePruneStrategy) Name() string { return "relevance" }

func (s *RelevancePruneStrategy) ShouldTrigger(msgs []types.RelayMessage, tokenCount, threshold int) bool {
	return tokenCount >= threshold && len(msgs) >= 20
}

func (s *RelevancePruneStrategy) Compact(ctx context.Context, sess *Session) (*compact.CompactResult, error) {
	raw := sess.Persistence().RawMessages()

	// Pruning goes by groups of a tool call and its results, so the recent tail
	// must start with a whole group too.
	recent := compact.AdjustIndexToPreserveAPIInvariants(raw, len(raw)-relevanceprune.DefaultCompactTailTurns)
	pruned := relevanceprune.PruneByRelevance(
		toPruneMessages(raw, time.Now()),
		relevanceprune.Options{
			TargetTokens:   s.TargetTokens,
			TaskContext:    lastPrompt(raw),
			PreserveRecent: len(raw) - recent,
			PreserveTools:  true,
			PreserveErrors: true,
		},
	)

	if len(pruned) < len(raw) {
		kept := make(map[int]bool, len(pruned))
		for _, m := range pruned {
			kept[m.Index] = true
		}
		out := []types.RelayMessage{{Role: "user", Content: "[Earlier conversation compacted to save context.]"}}
		for i, m := range raw {
			if kept[i] || sess.isRunPrompt(m) {
				out = append(out, m)
			}
		}
		sess.Persistence().ApplyCompaction(out, len(raw))
	}
	messages := sess.Persistence().RawMessages()
	return &compact.CompactResult{
		Messages:     messages,
		TokensBefore: token.EstimateTokens(raw),
		TokensAfter:  token.EstimateTokens(messages),
		Strategy:     "relevance",
	}, nil
}

// toPruneMessages adapts raw session messages to the relevance-prune shape.
func toPruneMessages(raw []types.RelayMessage, now time.Time) []relevanceprune.Message {
	out := make([]relevanceprune.Message, len(raw))
	for i, m := range raw {
		out[i] = relevanceprune.Message{
			Index:       i,
			Role:        m.Role,
			Content:     m.Content,
			Timestamp:   now.Add(time.Duration(i)),
			HasToolCall: len(m.ToolUse) > 0 || len(m.ToolResults) > 0,
			IsError:     hasErrorResult(m),
		}
	}
	return out
}

func hasErrorResult(m types.RelayMessage) bool {
	for _, tr := range m.ToolResults {
		if tr.IsError {
			return true
		}
	}
	return false
}
