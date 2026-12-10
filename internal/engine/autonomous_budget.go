package engine

import (
	"time"
)

// Bounded autonomous budget tracking, adopted from Prime Agent's autonomous
// mode: the agent runs within configured turn/token/time/continuation budgets
// and a status machine reports WHY a run stopped — budget_limited (with the
// specific budget hit) vs gate_passed vs error — so completion is honest
// ("a passed gate checks only what that gate verifies; reaching a limit does
// not imply task success").

// AutonomousReason classifies why a bounded run stopped.
type AutonomousReason string

const (
	ReasonRunning       AutonomousReason = "running"
	ReasonBudgetTokens  AutonomousReason = "budget_limited:tokens"
	ReasonBudgetTurns   AutonomousReason = "budget_limited:turns"
	ReasonBudgetTime    AutonomousReason = "budget_limited:time"
	ReasonBudgetConcurr AutonomousReason = "budget_limited:continuations"
	ReasonBudgetSteps   AutonomousReason = "budget_limited:steps"
	ReasonBudgetRequest AutonomousReason = "budget_limited:requests"
	ReasonBudgetTools   AutonomousReason = "budget_limited:tool_calls"
	ReasonBudgetCost    AutonomousReason = "budget_limited:cost_usd"
	ReasonGatePassed    AutonomousReason = "gate_passed"
	ReasonError         AutonomousReason = "error"
)

// AutonomousLimits are the configured bounds.
type AutonomousLimits struct {
	MaxTurns         int           `json:"max_turns,omitempty"`         // 0 = unlimited
	MaxTokens        int           `json:"max_tokens,omitempty"`        // 0 = unlimited
	MaxTime          time.Duration `json:"max_time,omitempty"`          // 0 = unlimited
	MaxContinuations int           `json:"max_continuations,omitempty"` // 0 = unlimited
	// P1-11 axes (see UsageLimits in usage_limits.go, which maps onto these
	// fields; AutonomousBudget stays the single tracking implementation).
	MaxSteps     int     `json:"max_steps,omitempty"`      // 0 = unlimited; one agent-loop step (LLM call + its tool batch)
	MaxRequests  int     `json:"max_requests,omitempty"`   // 0 = unlimited; LLM requests issued
	MaxToolCalls int     `json:"max_tool_calls,omitempty"` // 0 = unlimited; tool invocations executed
	MaxBudgetUSD float64 `json:"max_budget_usd,omitempty"` // 0 = unlimited; unified spend cap (settings max_budget_usd)
	// MaxCostUSD is the legacy alias of MaxBudgetUSD. When both are set the
	// tighter (smaller positive) cap wins, so the two names denote one cap.
	MaxCostUSD float64 `json:"max_cost_usd,omitempty"`
}

// costLimitUSD returns the unified effective spend cap: the tighter of
// MaxBudgetUSD/MaxCostUSD when set, else 0 (unlimited).
func (l AutonomousLimits) costLimitUSD() float64 {
	limit := 0.0
	for _, v := range []float64{l.MaxBudgetUSD, l.MaxCostUSD} {
		if v > 0 && (limit == 0 || v < limit) {
			limit = v
		}
	}
	return limit
}

// AutonomousStatus is the live tracking state.
type AutonomousStatus struct {
	Limits            AutonomousLimits `json:"limits"`
	TurnsUsed         int              `json:"turns_used"`
	TokensUsed        int              `json:"tokens_used"`
	TimeUsedSeconds   float64          `json:"time_used_seconds"`
	ContinuationsUsed int              `json:"continuations_used"`
	StepsUsed         int              `json:"steps_used"`
	RequestsUsed      int              `json:"requests_used"`
	ToolCallsUsed     int              `json:"tool_calls_used"`
	CostUSDUsed       float64          `json:"cost_usd_used"`
	Reason            AutonomousReason `json:"reason"`
	LastError         string           `json:"last_error,omitempty"`
	StartedAt         time.Time        `json:"started_at"`
}

// AutonomousBudget tracks a bounded autonomous run.
type AutonomousBudget struct {
	limits  AutonomousLimits
	status  AutonomousStatus
	started time.Time
}

// NewAutonomousBudget starts a bounded run with the given limits.
func NewAutonomousBudget(limits AutonomousLimits) *AutonomousBudget {
	return &AutonomousBudget{
		limits:  limits,
		status:  AutonomousStatus{Limits: limits, Reason: ReasonRunning, StartedAt: time.Now()},
		started: time.Now(),
	}
}

// RecordTurn increments the turn counter and reports the current reason.
func (b *AutonomousBudget) RecordTurn() AutonomousReason {
	b.status.TurnsUsed++
	return b.Check()
}

// RecordToken adds usage and reports the current reason.
func (b *AutonomousBudget) RecordToken(n int) AutonomousReason {
	b.status.TokensUsed += n
	return b.Check()
}

// RecordContinuation increments the continuation counter.
func (b *AutonomousBudget) RecordContinuation() AutonomousReason {
	b.status.ContinuationsUsed++
	return b.Check()
}

// RecordStep increments the agent-loop step counter.
func (b *AutonomousBudget) RecordStep() AutonomousReason {
	b.status.StepsUsed++
	return b.Check()
}

// RecordRequest increments the LLM-request counter.
func (b *AutonomousBudget) RecordRequest() AutonomousReason {
	b.status.RequestsUsed++
	return b.Check()
}

// RecordToolCalls adds executed tool invocations to the counter.
func (b *AutonomousBudget) RecordToolCalls(n int) AutonomousReason {
	if n > 0 {
		b.status.ToolCallsUsed += n
	}
	return b.Check()
}

// RecordCostUSD adds a spend delta.
func (b *AutonomousBudget) RecordCostUSD(delta float64) AutonomousReason {
	b.status.CostUSDUsed += delta
	return b.Check()
}

// SetCostUSD sets the spend counter to an absolute total (the session cost
// accumulator is authoritative; callers sync it here, mirroring
// lifecycle.LimitTracker.SetCostUSD).
func (b *AutonomousBudget) SetCostUSD(usd float64) AutonomousReason {
	b.status.CostUSDUsed = usd
	return b.Check()
}

// SetMaxBudgetUSD updates the unified spend cap, keeping MaxCostUSD in sync
// when it was unset (the SafetyLimits.MaxCostUSD contract, unified here).
func (b *AutonomousBudget) SetMaxBudgetUSD(f float64) {
	b.limits.MaxBudgetUSD = f
	if b.limits.MaxCostUSD == 0 {
		b.limits.MaxCostUSD = f
	}
	b.status.Limits = b.limits
}

// Check recomputes the status from budgets + elapsed time. Once a terminal
// reason is reached it stays terminal (first budget hit wins).
func (b *AutonomousBudget) Check() AutonomousReason {
	if b.status.Reason != ReasonRunning {
		return b.status.Reason
	}
	b.status.TimeUsedSeconds = time.Since(b.started).Seconds()
	costLimit := b.limits.costLimitUSD()
	switch {
	case b.limits.MaxTurns > 0 && b.status.TurnsUsed >= b.limits.MaxTurns:
		b.status.Reason = ReasonBudgetTurns
	case b.limits.MaxSteps > 0 && b.status.StepsUsed >= b.limits.MaxSteps:
		b.status.Reason = ReasonBudgetSteps
	case b.limits.MaxRequests > 0 && b.status.RequestsUsed >= b.limits.MaxRequests:
		b.status.Reason = ReasonBudgetRequest
	case b.limits.MaxTokens > 0 && b.status.TokensUsed >= b.limits.MaxTokens:
		b.status.Reason = ReasonBudgetTokens
	case b.limits.MaxToolCalls > 0 && b.status.ToolCallsUsed >= b.limits.MaxToolCalls:
		b.status.Reason = ReasonBudgetTools
	case costLimit > 0 && b.status.CostUSDUsed >= costLimit:
		b.status.Reason = ReasonBudgetCost
	case b.limits.MaxContinuations > 0 && b.status.ContinuationsUsed >= b.limits.MaxContinuations:
		b.status.Reason = ReasonBudgetConcurr
	case b.limits.MaxTime > 0 && time.Since(b.started) >= b.limits.MaxTime:
		b.status.Reason = ReasonBudgetTime
	}
	return b.status.Reason
}

// MarkGatePassed records that a configured quality gate succeeded.
func (b *AutonomousBudget) MarkGatePassed() {
	if b.status.Reason == ReasonRunning {
		b.status.Reason = ReasonGatePassed
	}
}

// MarkError records a run error.
func (b *AutonomousBudget) MarkError(errMsg string) {
	b.status.Reason = ReasonError
	b.status.LastError = errMsg
}

// Status returns a copy of the live status.
func (b *AutonomousBudget) Status() AutonomousStatus { return b.status }

// Running reports whether the run should continue (not terminal).
func (b *AutonomousBudget) Running() bool { return b.status.Reason == ReasonRunning }

// StopReason returns the terminal reason, or ReasonRunning if still running.
func (b *AutonomousBudget) StopReason() AutonomousReason { return b.status.Reason }
