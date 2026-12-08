package engine

import (
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/token"
)

// RetrievalDecision captures whether retrieval was used and its outcome.
type RetrievalDecision struct {
	Query          string    `json:"query"`
	ShouldRetrieve bool      `json:"should_retrieve"`
	DidRetrieve    bool      `json:"did_retrieve"`
	WasHelpful     bool      `json:"was_helpful"`
	TokensSaved    int       `json:"tokens_saved"`
	Timestamp      time.Time `json:"timestamp"`
	QueryType      string    `json:"query_type"` // "simple", "complex", "navigation", "debug"
}

// Helper functions for query classification

func estimateTokens(text string) int {
	// BPE-based estimate via the token engine instead of the len/4 char
	// heuristic, which systematically undercounts code-heavy text.
	return token.CountTokensFast(text)
}
