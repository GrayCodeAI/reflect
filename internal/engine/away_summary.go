package engine

import (
	"time"
)

// ─────────────────────────────────────────────────────────────────────────────
// AwaySummary — generates a brief recap when the user returns after stepping
// away from a session.
// ─────────────────────────────────────────────────────────────────────────────

// AwaySummaryConfig controls away summary behavior.
type AwaySummaryConfig struct {
	Enabled       bool
	IdleThreshold time.Duration // minimum idle time to trigger summary
	MaxMessages   int           // number of recent messages to include in context
}
