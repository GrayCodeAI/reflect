// Package evalloop evaluates the full reflect agent end-to-end by driving the real
// engine Session and tool loop against a task, rather than invoking an LLM
// directly. It runs in an isolated working directory and snapshots the session
// transcript as an eval artifact.
//
// The LLM backend is injected as an engine.ChatClient, so real evaluations use
// a provider-bound client while CI smoke runs use a deterministic mock client
// with no external credentials.
package evalloop

import (
	"context"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
)

// Event is a normalized view of one agent-loop step for evaluation reporting.
type Event struct {
	Type       string              `json:"type"` // "content", "error", "tool", ...
	Content    string              `json:"content,omitempty"`
	Timestamp  time.Time           `json:"timestamp"`
	ToolName   string              `json:"tool_name,omitempty"`
	ToolID     string              `json:"tool_id,omitempty"`
	ToolState  string              `json:"tool_state,omitempty"`
	ToolReason string              `json:"tool_reason,omitempty"`
	Usage      *engine.StreamUsage `json:"usage,omitempty"`
}

// Result is the outcome of one agent-runtime evaluation.
type Result struct {
	// Model and Provider identify the backend that produced this run.
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
	// Output is the concatenated assistant output produced by the loop.
	Output string `json:"output"`
	// Events are the normalized loop events in order.
	Events []Event `json:"events"`
	// TokensEstimated identifies runs where one or more turns omitted provider usage.
	// CostUSD uses the session pricing model. Local scripted runs are free.
	TokensEstimated bool `json:"tokens_estimated,omitempty"`
	TokensUsed      int  `json:"tokens_used"`
	// PromptTokens/CompletionTokens are the per-axis splits behind
	// TokensUsed; CachedTokens is cache-read and CacheWriteTokens is
	// cache-write, from the same cost snapshot. Zero means unset.
	PromptTokens     int     `json:"prompt_tokens,omitempty"`
	CompletionTokens int     `json:"completion_tokens,omitempty"`
	CachedTokens     int     `json:"cached_tokens,omitempty"`
	CacheWriteTokens int     `json:"cache_write_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd"`
	// PriceKnown excludes the tier-based estimates used for unpriced models.
	PriceKnown bool `json:"price_known"`
	// Transcript is the snapshot of the session's raw messages, for offline
	// replay of a failing run.
	Transcript []byte `json:"-"`
	// Duration is the wall-clock time of the run.
	Duration time.Duration `json:"duration"`
	// ReproHash is a deterministic SHA-256 over the run inputs (model,
	// provider, prompt, config version) and the transcript, enabling identical
	// runs to be compared or cached.
	ReproHash string `json:"repro_hash,omitempty"`
}

// Runtime executes one agent-runtime evaluation.
type Runtime interface {
	// Run drives the agent loop for prompt inside workDir and returns a Result.
	Run(ctx context.Context, workDir, prompt string) (Result, error)
}

// Config configures a SessionRuntime.
type Config struct {
	// SystemPrompt is injected as the session system prompt.
	SystemPrompt string
	// MaxTurns caps the agent loop (0 = engine default).
	MaxTurns int
}

// DefaultConfig returns a sane default configuration.
func DefaultConfig() Config {
	return Config{SystemPrompt: "You are an evaluation agent. Complete the requested task."}
}
