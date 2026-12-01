package branching

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/cost"
	"github.com/GrayCodeAI/reflect/internal/provider/routing"
)

// CascadeRouter selects the optimal model for each request based on task complexity.
// It uses pre-request classification (before we have a response) to route:
//   - simple/chat tasks -> cheap model (haiku)
//   - debug/review/refactor -> mid model (sonnet)
//   - generation -> expensive model (opus)
//
// The router also tracks routing decisions for analytics.
type CascadeRouter struct {
	Enabled      bool
	FrugalMode   bool   // more aggressive downgrading
	DefaultModel string // fallback when classification is inconclusive
	Roles        routing.ModelRoles

	mu        sync.Mutex
	decisions []RoutingDecision
}

// RoutingDecision records a single model selection event.
type RoutingDecision struct {
	OriginalModel string    `json:"original_model"`
	SelectedModel string    `json:"selected_model"`
	TaskType      string    `json:"task_type"`
	Reason        string    `json:"reason"`
	Timestamp     time.Time `json:"timestamp"`
}

// ModelTier represents the cost tier of a model.
type ModelTier int

const (
	TierCheap     ModelTier = iota // haiku-class
	TierMid                        // sonnet-class
	TierExpensive                  // opus-class
)

// NewCascadeRouter creates a router with sensible defaults.
// The defaultModel is used as the fallback when classification yields no
// strong signal and no role-specific model is configured.
func NewCascadeRouter(defaultModel string, roles routing.ModelRoles) *CascadeRouter {
	return &CascadeRouter{
		Enabled:      true,
		DefaultModel: defaultModel,
		Roles:        roles,
	}
}

// SelectModel picks the best model for a given prompt. If userOverride is
// non-empty the user's explicit choice always wins (override is never
// downgraded). The returned string is the model name to use for the API call.
func (cr *CascadeRouter) SelectModel(prompt string, currentModel string, userOverride string) string {
	cr.mu.Lock()
	enabled := cr.Enabled
	frugal := cr.FrugalMode
	roles := cr.Roles
	defaultModel := cr.DefaultModel
	cr.mu.Unlock()

	if !enabled {
		return pickModel(currentModel, defaultModel)
	}

	// User-explicit override always wins.
	if strings.TrimSpace(userOverride) != "" {
		cr.record(currentModel, userOverride, "override", "user explicitly selected model")
		return userOverride
	}

	taskType := classifyPrompt(prompt)
	selected := modelForTask(taskType, frugal, roles, defaultModel)
	if strings.TrimSpace(selected) == "" {
		selected = pickModel(currentModel, defaultModel)
	}

	// When frugal mode is off, never downgrade from what was already set --
	// only upgrade or keep the same tier.
	if !frugal && strings.TrimSpace(selected) != "" && strings.TrimSpace(currentModel) != "" &&
		routing.CostTierOf(selected) < routing.CostTierOf(currentModel) {
		selected = currentModel
	}
	if strings.TrimSpace(selected) == "" {
		selected = pickModel(currentModel, defaultModel)
	}

	reason := fmt.Sprintf("classified as %q", taskType)
	if frugal {
		reason += " (frugal)"
	}
	cr.record(currentModel, selected, taskType, reason)
	return selected
}

// Decisions returns a snapshot of all routing decisions made so far.
func (cr *CascadeRouter) Decisions() []RoutingDecision {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	out := make([]RoutingDecision, len(cr.decisions))
	copy(out, cr.decisions)
	return out
}

// DecisionCount returns how many routing decisions have been recorded.
func (cr *CascadeRouter) DecisionCount() int {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return len(cr.decisions)
}

// Savings estimates the USD saved by routing decisions compared to always
// using the most expensive model. This is a rough heuristic: it sums the
// per-million-token price difference for each decision where the selected
// model is cheaper than the original.
func (cr *CascadeRouter) Savings() float64 {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	var saved float64
	for _, d := range cr.decisions {
		origIn, _ := cost.ModelPricing(d.OriginalModel)
		selIn, _ := cost.ModelPricing(d.SelectedModel)
		if selIn < origIn {
			// Rough estimate: assume 4000 input tokens per request.
			saved += (origIn - selIn) * 4000 / 1_000_000
		}
	}
	return saved
}

// Summary returns a human-readable summary of routing activity.
func (cr *CascadeRouter) Summary() string {
	cr.mu.Lock()
	defer cr.mu.Unlock()

	if len(cr.decisions) == 0 {
		return "Cascade router: no decisions recorded."
	}

	counts := map[string]int{}
	downgrades := 0
	upgrades := 0
	unchanged := 0
	for _, d := range cr.decisions {
		counts[d.TaskType]++
		origTier := routing.CostTierOf(d.OriginalModel)
		selTier := routing.CostTierOf(d.SelectedModel)
		switch {
		case selTier < origTier:
			downgrades++
		case selTier > origTier:
			upgrades++
		default:
			unchanged++
		}
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("Cascade router: %d decisions", len(cr.decisions)))
	b.WriteString(fmt.Sprintf(" (%d downgrades, %d upgrades, %d unchanged)\n", downgrades, upgrades, unchanged))
	for task, n := range counts {
		b.WriteString(fmt.Sprintf("  %-12s %d\n", task, n))
	}
	return b.String()
}

// classifyPrompt determines the task type from the prompt alone (pre-response).
// It mirrors the keyword heuristics in analytics.ClassifyTask but operates
// without a response, so response-length and code-block checks are skipped.
func classifyPrompt(prompt string) string {
	lower := strings.ToLower(prompt)

	// Debug: error-related prompts.
	if promptContainsAny(lower, "fix", "bug", "error", "debug", "broken", "failing", "crash", "panic", "stack trace") {
		return "debug"
	}

	// Refactor: restructuring-related prompts.
	if promptContainsAny(lower, "refactor", "rename", "reorganize", "simplify", "clean up", "restructure", "extract") {
		return "refactor"
	}

	// Review: code review prompts.
	if promptContainsAny(lower, "review", "check this", "look over", "feedback", "critique", "audit") {
		return "review"
	}

	// Generation: code creation prompts.
	if promptContainsAny(lower, "implement", "create", "write", "build", "generate", "scaffold", "add a new") {
		return "generation"
	}

	// Chat / explanation: conversational prompts.
	if promptContainsAny(lower, "explain", "what is", "how does", "why", "tell me", "describe") {
		return "chat"
	}

	// Simple: very short prompts with no strong signal.
	words := strings.Fields(prompt)
	if len(words) <= 8 {
		return "simple"
	}

	return "chat"
}

// SetRoles atomically replaces the role models used by the router.
func (cr *CascadeRouter) SetRoles(roles routing.ModelRoles) {
	cr.mu.Lock()
	cr.Roles = roles
	cr.mu.Unlock()
}

// SetDefaultModel atomically replaces the fallback model.
func (cr *CascadeRouter) SetDefaultModel(model string) {
	cr.mu.Lock()
	cr.DefaultModel = model
	cr.mu.Unlock()
}

// modelForTask maps a task type to the appropriate model using configured roles
// and relay catalog tier defaults. Roles/default are passed in so the decision
// is made against one coherent snapshot rather than racing a concurrent update.
func modelForTask(taskType string, frugal bool, roles routing.ModelRoles, defaultModel string) string {
	tier := routing.SuggestTierForTask(taskType)

	switch tier {
	case routing.TierHaiku:
		if m := roles.Commit; m != "" {
			return m
		}
		return defaultFor(TierCheap, defaultModel)
	case routing.TierSonnet:
		if frugal {
			if taskType == "chat" || taskType == "review" {
				if m := roles.Commit; m != "" {
					return m
				}
				return defaultFor(TierCheap, defaultModel)
			}
		}
		if m := roles.Reviewer; m != "" {
			return m
		}
		return defaultFor(TierMid, defaultModel)
	case routing.TierOpus:
		if frugal {
			if m := roles.Coder; m != "" {
				return m
			}
			return defaultFor(TierMid, defaultModel)
		}
		if m := roles.Planner; m != "" {
			return m
		}
		return defaultFor(TierExpensive, defaultModel)
	default:
		return pickModel("", defaultModel)
	}
}

// defaultFor returns the best model for a given cost tier via relay catalog tier defaults.
func defaultFor(tier ModelTier, defaultModel string) string {
	provider := ""
	if info, ok := routing.Find(defaultModel); ok {
		provider = info.Provider
	}
	switch tier {
	case TierCheap:
		return routing.CheapestForProvider(provider, pickModel("", defaultModel))
	case TierExpensive:
		return routing.MostExpensiveForProvider(provider, pickModel("", defaultModel))
	default:
		return routing.PreferredModelForTier(provider, routing.TierSonnet, pickModel("", defaultModel))
	}
}

// pickModel returns m if non-empty, otherwise defaultModel.
func pickModel(m, defaultModel string) string {
	if strings.TrimSpace(m) != "" {
		return m
	}
	if strings.TrimSpace(defaultModel) != "" {
		return defaultModel
	}
	return ""
}

// record appends a routing decision to the history.
func (cr *CascadeRouter) record(original, selected, taskType, reason string) {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	cr.decisions = append(cr.decisions, RoutingDecision{
		OriginalModel: original,
		SelectedModel: selected,
		TaskType:      taskType,
		Reason:        reason,
		Timestamp:     time.Now(),
	})
}

// promptContainsAny checks whether s contains any of the given substrings.
// This is the engine-local equivalent of analytics.containsAny (which is
// unexported).
func promptContainsAny(s string, substrs ...string) bool {
	for _, sub := range substrs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
