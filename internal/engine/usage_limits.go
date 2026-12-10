package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/securitylog"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// UsageLimits (P1-11, G21) are host-enforced per-run ceilings checked on
// every agent-loop step. Every field is opt-in: zero means unlimited, so
// the zero value preserves today's behaviour exactly (no behaviour change
// unless configured in settings).
//
// This is distinct from engine/token.UsageLimits (rolling hourly/daily/
// session token windows) and from lifecycle.SafetyLimits (per-request
// tool/file/bash caps with shipped defaults): UsageLimits is the single
// typed, per-run budget surface whose trip produces a
// *UsageLimitExceededError carrying the partial result. Its tracking
// implementation reuses AutonomousBudget (extended with these axes) rather
// than duplicating counters — see AutonomousLimits().
//
// Token and cost counts are Relay-reported usage as recorded by the stream
// loop (no provider code in Reflect); when a provider omits usage the loop
// already substitutes its existing estimate before recording.
type UsageLimits struct {
	MaxSteps     int           `json:"max_steps,omitempty"`      // agent-loop steps (LLM call + tool batch); 0 = unlimited
	MaxRequests  int           `json:"max_requests,omitempty"`   // LLM requests issued; 0 = unlimited
	TokenBudget  int           `json:"token_budget,omitempty"`   // total tokens (prompt+completion, Relay-reported); 0 = unlimited
	WallClock    time.Duration `json:"wall_clock,omitempty"`     // elapsed run duration; 0 = unlimited
	MaxToolCalls int           `json:"max_tool_calls,omitempty"` // tool invocations executed; 0 = unlimited
	// MaxCostUSD is the unified spend cap. It merges settings
	// max_budget_usd (the pre-existing per-session cap enforced in
	// stream.go) with this surface: configured once, enforced here and by
	// the legacy check against the same value. 0 = unlimited.
	MaxCostUSD float64 `json:"max_cost_usd,omitempty"`
	// MaxTurns is the legacy autonomous-budget name for MaxSteps. When
	// MaxSteps is unset a positive MaxTurns is treated as the step cap.
	MaxTurns int `json:"max_turns,omitempty"`
	// MaxContinuations is retained from AutonomousLimits for embedders
	// driving continuation-style runs. 0 = unlimited.
	MaxContinuations int `json:"max_continuations,omitempty"`

	// Per-project / per-agent cumulative quotas (G21 quotas+alerts). These
	// are soft ceilings over persisted cumulative counters: crossing 80%
	// or 100% emits an alert (TUI/stderr notice + security-log entry) but
	// does not by itself stop the run — the hard per-run stop is the
	// fields above. 0 = unlimited/no tracking.
	ProjectTokenQuota   int     `json:"project_token_quota,omitempty"`
	ProjectCostQuotaUSD float64 `json:"project_cost_quota_usd,omitempty"`
	AgentTokenQuota     int     `json:"agent_token_quota,omitempty"`
	AgentCostQuotaUSD   float64 `json:"agent_cost_quota_usd,omitempty"`
	// QuotaPath overrides the persisted quota-counter file location
	// (default: storage.StateDir()/usage_quotas.json). Hosts/tests only;
	// never loaded from settings files.
	QuotaPath string `json:"-"`
}

// EffectiveMaxSteps returns the step cap, falling back to the legacy
// MaxTurns name when MaxSteps is unset.
func (l UsageLimits) EffectiveMaxSteps() int {
	if l.MaxSteps > 0 {
		return l.MaxSteps
	}
	return l.MaxTurns
}

// Validate rejects negative caps (zero always means unlimited).
func (l UsageLimits) Validate() error {
	for _, f := range []struct {
		name string
		v    int
	}{
		{"max_steps", l.MaxSteps}, {"max_requests", l.MaxRequests},
		{"token_budget", l.TokenBudget}, {"max_tool_calls", l.MaxToolCalls},
		{"max_turns", l.MaxTurns}, {"max_continuations", l.MaxContinuations},
		{"project_token_quota", l.ProjectTokenQuota}, {"agent_token_quota", l.AgentTokenQuota},
	} {
		if f.v < 0 {
			return fmt.Errorf("usage limits: %s must be >= 0 (0 = unlimited), got %d", f.name, f.v)
		}
	}
	if l.WallClock < 0 {
		return fmt.Errorf("usage limits: wall_clock must be >= 0 (0 = unlimited), got %s", l.WallClock)
	}
	for _, f := range []struct {
		name string
		v    float64
	}{
		{"max_cost_usd", l.MaxCostUSD}, {"project_cost_quota_usd", l.ProjectCostQuotaUSD}, {"agent_cost_quota_usd", l.AgentCostQuotaUSD},
	} {
		if f.v < 0 {
			return fmt.Errorf("usage limits: %s must be >= 0 (0 = unlimited), got %f", f.name, f.v)
		}
	}
	return nil
}

// HardEnabled reports whether any per-run hard ceiling is configured.
func (l UsageLimits) HardEnabled() bool {
	return l.EffectiveMaxSteps() > 0 || l.MaxRequests > 0 || l.TokenBudget > 0 ||
		l.WallClock > 0 || l.MaxToolCalls > 0 || l.MaxCostUSD > 0 || l.MaxContinuations > 0
}

// QuotaEnabled reports whether any cumulative project/agent quota is set.
func (l UsageLimits) QuotaEnabled() bool {
	return l.ProjectTokenQuota > 0 || l.ProjectCostQuotaUSD > 0 || l.AgentTokenQuota > 0 || l.AgentCostQuotaUSD > 0
}

// IsZero reports the fully-unlimited configuration (today's behaviour).
func (l UsageLimits) IsZero() bool { return !l.HardEnabled() && !l.QuotaEnabled() }

// AutonomousLimits maps UsageLimits onto the extended AutonomousBudget —
// the single tracking implementation this surface reuses.
func (l UsageLimits) AutonomousLimits() AutonomousLimits {
	return AutonomousLimits{
		MaxTurns:         l.MaxTurns,
		MaxSteps:         l.EffectiveMaxSteps(),
		MaxRequests:      l.MaxRequests,
		MaxTokens:        l.TokenBudget,
		MaxTime:          l.WallClock,
		MaxToolCalls:     l.MaxToolCalls,
		MaxBudgetUSD:     l.MaxCostUSD,
		MaxCostUSD:       l.MaxCostUSD,
		MaxContinuations: l.MaxContinuations,
	}
}

// UsageAxis names the budget axis that tripped.
type UsageAxis string

const (
	UsageAxisSteps       UsageAxis = "steps"
	UsageAxisRequests    UsageAxis = "requests"
	UsageAxisTokens      UsageAxis = "tokens"
	UsageAxisWallClock   UsageAxis = "wall_clock"
	UsageAxisToolCalls   UsageAxis = "tool_calls"
	UsageAxisCostUSD     UsageAxis = "cost_usd"
	UsageAxisTurns       UsageAxis = "turns"
	UsageAxisContinuatio UsageAxis = "continuations"
)

// ErrUsageLimitExceeded is the sentinel wrapped by UsageLimitExceededError.
var ErrUsageLimitExceeded = errors.New("usage limit exceeded")

// UsageLimitExceededError is the typed trip error. It carries the axis that
// tripped, the used/limit values, and Partial — the turn summary so far
// (latest assistant text recorded by the loop) — so callers can surface
// honest partial progress instead of implying task success.
type UsageLimitExceededError struct {
	Axis     UsageAxis
	Used     int64
	Limit    int64
	UsedUSD  float64
	LimitUSD float64
	Elapsed  time.Duration
	Partial  string
	Reason   AutonomousReason
}

func (e *UsageLimitExceededError) Error() string {
	switch e.Axis {
	case UsageAxisCostUSD:
		return fmt.Sprintf("usage limit exceeded: cost_usd $%.2f spent of $%.2f cap", e.UsedUSD, e.LimitUSD)
	case UsageAxisWallClock:
		return fmt.Sprintf("usage limit exceeded: wall_clock %s elapsed of %s cap", e.Elapsed.Round(time.Millisecond), time.Duration(e.Limit))
	default:
		return fmt.Sprintf("usage limit exceeded: %s %d of %d cap", string(e.Axis), e.Used, e.Limit)
	}
}

// Unwrap exposes ErrUsageLimitExceeded for errors.Is checks.
func (e *UsageLimitExceededError) Unwrap() error { return ErrUsageLimitExceeded }

// IsUsageLimitExceeded reports whether err is a typed usage-limit trip.
func IsUsageLimitExceeded(err error) bool {
	var exceeded *UsageLimitExceededError
	return errors.As(err, &exceeded)
}

// partialResultMaxRunes bounds the partial summary carried by the error.
const partialResultMaxRunes = 2000

func truncatePartial(s string) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > partialResultMaxRunes {
		return string(r[:partialResultMaxRunes]) + "…"
	}
	return s
}

// UsageBudget is the thread-safe runtime tracker wrapping AutonomousBudget.
// Zero (unconfigured) UsageLimits produce a budget that never trips.
type UsageBudget struct {
	mu        sync.Mutex
	limits    UsageLimits
	budget    *AutonomousBudget
	partial   string
	lastCost  float64
	startedAt time.Time
}

// NewUsageBudget starts tracking a run under limits.
func NewUsageBudget(limits UsageLimits) *UsageBudget {
	return &UsageBudget{
		limits:    limits,
		budget:    NewAutonomousBudget(limits.AutonomousLimits()),
		startedAt: time.Now(),
	}
}

// Budget returns the underlying AutonomousBudget (the reused tracker).
func (b *UsageBudget) Budget() *AutonomousBudget { return b.budget }

// Limits returns the configured ceilings.
func (b *UsageBudget) Limits() UsageLimits {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limits
}

// SetPartial records the latest turn summary so far, carried into any
// future exceedance error.
func (b *UsageBudget) SetPartial(partial string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p := truncatePartial(partial); p != "" {
		b.partial = p
	}
}

// Partial returns the stored partial summary.
func (b *UsageBudget) Partial() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.partial
}

// RecordStep records one completed agent-loop step. The stream loop calls
// this at iteration end and surfaces the trip at the next guard check, so
// the final permitted step's tool batch still executes.
func (b *UsageBudget) RecordStep(partial string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.setPartialLocked(partial)
	b.budget.RecordStep()
	return b.exceededLocked()
}

// RecordTurn records one user turn (legacy autonomous axis).
func (b *UsageBudget) RecordTurn(partial string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.setPartialLocked(partial)
	b.budget.RecordTurn()
	return b.exceededLocked()
}

// RecordToolCalls records executed tool invocations.
func (b *UsageBudget) RecordToolCalls(n int, partial string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.setPartialLocked(partial)
	b.budget.RecordToolCalls(n)
	return b.exceededLocked()
}

// RecordRequest records one issued LLM request: its Relay-reported token
// total and the session's absolute spend total (synced, not delta-added, so
// repeated calls cannot double-count).
func (b *UsageBudget) RecordRequest(tokens int, totalCostUSD float64, partial string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.setPartialLocked(partial)
	b.budget.RecordRequest()
	if tokens > 0 {
		b.budget.RecordToken(tokens)
	}
	b.lastCost = totalCostUSD
	b.budget.SetCostUSD(totalCostUSD)
	return b.exceededLocked()
}

// Check reports whether any ceiling has tripped without recording new
// usage (wall-clock trips surface here at the next step boundary).
func (b *UsageBudget) Check() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.budget.Check()
	return b.exceededLocked()
}

// Snapshot returns the underlying budget status.
func (b *UsageBudget) Snapshot() AutonomousStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.budget.Status()
}

// SetCostLimit updates the unified spend cap (Session.SetMaxBudgetUSD sync).
func (b *UsageBudget) SetCostLimit(usd float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.limits.MaxCostUSD = usd
	b.budget.SetMaxBudgetUSD(usd)
}

func (b *UsageBudget) setPartialLocked(partial string) {
	if p := truncatePartial(partial); p != "" {
		b.partial = p
	}
}

// exceededLocked builds the typed error when the budget reason is a budget
// trip. Caller must hold b.mu (Snapshot is safe to call: AutonomousBudget
// has no lock of its own and the wrapper serializes access).
func (b *UsageBudget) exceededLocked() error {
	status := b.budget.Status()
	reason := status.Reason
	switch reason {
	case ReasonBudgetSteps, ReasonBudgetRequest, ReasonBudgetTokens, ReasonBudgetTools,
		ReasonBudgetCost, ReasonBudgetTurns, ReasonBudgetConcurr, ReasonBudgetTime:
		// budget trip
	default:
		return nil
	}
	err := &UsageLimitExceededError{
		Partial: b.partial,
		Reason:  reason,
		Elapsed: time.Since(b.startedAt),
	}
	limits := status.Limits
	switch reason {
	case ReasonBudgetSteps:
		err.Axis, err.Used, err.Limit = UsageAxisSteps, int64(status.StepsUsed), int64(limits.MaxSteps)
	case ReasonBudgetRequest:
		err.Axis, err.Used, err.Limit = UsageAxisRequests, int64(status.RequestsUsed), int64(limits.MaxRequests)
	case ReasonBudgetTokens:
		err.Axis, err.Used, err.Limit = UsageAxisTokens, int64(status.TokensUsed), int64(limits.MaxTokens)
	case ReasonBudgetTools:
		err.Axis, err.Used, err.Limit = UsageAxisToolCalls, int64(status.ToolCallsUsed), int64(limits.MaxToolCalls)
	case ReasonBudgetCost:
		err.Axis, err.UsedUSD, err.LimitUSD = UsageAxisCostUSD, status.CostUSDUsed, limits.costLimitUSD()
	case ReasonBudgetTurns:
		err.Axis, err.Used, err.Limit = UsageAxisTurns, int64(status.TurnsUsed), int64(limits.MaxTurns)
	case ReasonBudgetConcurr:
		err.Axis, err.Used, err.Limit = UsageAxisContinuatio, int64(status.ContinuationsUsed), int64(limits.MaxContinuations)
	case ReasonBudgetTime:
		err.Axis, err.Used, err.Limit = UsageAxisWallClock, int64(err.Elapsed), int64(limits.MaxTime)
	}
	return err
}

// usageTotalTokens returns the Relay-reported total for one response.
func usageTotalTokens(usage *types.RelayUsage) int {
	if usage == nil {
		return 0
	}
	if usage.TotalTokens > 0 {
		return usage.TotalTokens
	}
	return usage.PromptTokens + usage.CompletionTokens
}

// --- Session integration -------------------------------------------------

// SetUsageLimits installs host-enforced UsageLimits for this session and
// (re)creates the runtime budget + quota store. An all-zero configuration
// disables both, preserving the unlimited default. Call before Stream for
// per-run semantics; counters restart with each call.
func (s *Session) SetUsageLimits(limits UsageLimits) error {
	if s == nil {
		return nil
	}
	if err := limits.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if limits.HardEnabled() {
		s.usage = NewUsageBudget(limits)
	} else {
		s.usage = nil
	}
	if limits.QuotaEnabled() {
		path := limits.QuotaPath
		if path == "" {
			path = DefaultQuotaPath()
		}
		s.quota = NewQuotaStore(path, QuotaLimits{
			ProjectTokens: limits.ProjectTokenQuota, ProjectCostUSD: limits.ProjectCostQuotaUSD,
			AgentTokens: limits.AgentTokenQuota, AgentCostUSD: limits.AgentCostQuotaUSD,
		})
	} else {
		s.quota = nil
	}
	return nil
}

// UsageBudget returns the session's runtime usage budget, or nil when no
// hard UsageLimits are configured.
func (s *Session) UsageBudget() *UsageBudget { return s.usageBudgetIfSet() }

func (s *Session) usageBudgetIfSet() *UsageBudget {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.usage
}

func (s *Session) quotaStoreIfSet() *QuotaStore {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.quota
}

// emitUsageLimitExceeded surfaces a typed trip on the stream (with the
// partial result) and records it in the tamper-evident security log.
func (s *Session) emitUsageLimitExceeded(ch chan<- StreamEvent, err error) {
	content := "\n\n" + err.Error()
	var exceeded *UsageLimitExceededError
	if errors.As(err, &exceeded) && exceeded.Partial != "" {
		content += "\n\nPartial result so far: " + exceeded.Partial
	}
	ch <- StreamEvent{Type: "content", Content: content}
	s.recordUsageAudit("usage_limit_exceeded", err.Error())
	ch <- StreamEvent{Type: "done"}
}

// recordUsageAudit appends a usage-limit/quota event to the session's
// tamper-evident security log (skipped for eval sessions, mirroring the
// usage-ledger skip in recordStreamUsage).
func (s *Session) recordUsageAudit(eventType, detail string) {
	if s == nil || s.evalStateDir != "" {
		return
	}
	s.secLog().record(securitylog.SeverityWarning, eventType, detail, "", s.executionGraphSessionID())
}

// --- Per-project / per-agent quotas (persisted counters + alerts) --------

// QuotaLimits are the cumulative soft ceilings for project/agent counters.
type QuotaLimits struct {
	ProjectTokens  int     `json:"project_token_quota,omitempty"`
	ProjectCostUSD float64 `json:"project_cost_quota_usd,omitempty"`
	AgentTokens    int     `json:"agent_token_quota,omitempty"`
	AgentCostUSD   float64 `json:"agent_cost_quota_usd,omitempty"`
}

// Enabled reports whether any quota ceiling is configured.
func (l QuotaLimits) Enabled() bool {
	return l.ProjectTokens > 0 || l.ProjectCostUSD > 0 || l.AgentTokens > 0 || l.AgentCostUSD > 0
}

// QuotaAlert fires once per scope/axis/threshold crossing (80% warning,
// 100% limit_reached).
type QuotaAlert struct {
	Scope  string  // "project" or "agent"
	Key    string  // project path or agent type
	Axis   string  // "tokens" or "cost_usd"
	Level  string  // "warning" (80%) or "limit_reached" (100%)
	Pct    float64 // percent of quota consumed
	Used   float64
	Limit  float64
	Detail string
}

type quotaCounter struct {
	Tokens   int             `json:"tokens"`
	CostUSD  float64         `json:"cost_usd"`
	Requests int             `json:"requests"`
	Alerted  map[string]bool `json:"alerted,omitempty"`
}

type quotaFile struct {
	Version  int                      `json:"version"`
	Projects map[string]*quotaCounter `json:"projects,omitempty"`
	Agents   map[string]*quotaCounter `json:"agents,omitempty"`
}

// QuotaStore persists cumulative per-project (keyed by project path) and
// per-agent-type counters as local JSON. It performs no network I/O;
// alert delivery is the caller's (TUI/stderr notice + audit log), with the
// pre-existing completion-notify webhook reusable by hosts that forward
// QuotaAlert details through notify.SendCompletion.
type QuotaStore struct {
	mu     sync.Mutex
	path   string
	limits QuotaLimits
	data   *quotaFile
	loaded bool
}

// DefaultQuotaPath returns the default persisted quota-counter location.
func DefaultQuotaPath() string {
	return filepath.Join(storage.StateDir(), "usage_quotas.json")
}

// NewQuotaStore creates a store over the JSON file at path. A disabled
// (all-zero) limit set records nothing and writes no file.
func NewQuotaStore(path string, limits QuotaLimits) *QuotaStore {
	return &QuotaStore{path: path, limits: limits}
}

// Limits returns the configured quota ceilings.
func (q *QuotaStore) Limits() QuotaLimits { return q.limits }

// Record adds one request's usage to the project (and agent, when agentType
// is the subagent type from UsageAttribution) counters, persists them, and
// returns any threshold alerts newly crossed. With quotas disabled it is a
// no-op (no file write).
func (q *QuotaStore) Record(projectPath, agentType string, tokens int, costUSD float64) ([]QuotaAlert, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q == nil || !q.limits.Enabled() {
		return nil, nil
	}
	if err := q.loadLocked(); err != nil {
		return nil, err
	}
	var alerts []QuotaAlert
	if strings.TrimSpace(projectPath) != "" {
		c := q.counterLocked(q.data.Projects, projectPath)
		c.Tokens += tokens
		c.CostUSD += costUSD
		c.Requests++
		alerts = append(alerts, checkQuotaAlerts("project", projectPath, c, float64(q.limits.ProjectTokens), q.limits.ProjectCostUSD)...)
	}
	if strings.TrimSpace(agentType) != "" {
		c := q.counterLocked(q.data.Agents, agentType)
		c.Tokens += tokens
		c.CostUSD += costUSD
		c.Requests++
		alerts = append(alerts, checkQuotaAlerts("agent", agentType, c, float64(q.limits.AgentTokens), q.limits.AgentCostUSD)...)
	}
	if err := q.saveLocked(); err != nil {
		return alerts, err
	}
	return alerts, nil
}

// Counter returns a copy of the persisted counter for a scope key.
func (q *QuotaStore) Counter(scope, key string) (quotaCounter, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q == nil || !q.limits.Enabled() {
		return quotaCounter{}, false
	}
	if err := q.loadLocked(); err != nil {
		return quotaCounter{}, false
	}
	m := q.data.Projects
	if scope == "agent" {
		m = q.data.Agents
	}
	c, ok := m[key]
	if !ok {
		return quotaCounter{}, false
	}
	cp := *c
	if c.Alerted != nil {
		cp.Alerted = make(map[string]bool, len(c.Alerted))
		for k, v := range c.Alerted {
			cp.Alerted[k] = v
		}
	}
	return cp, true
}

// Reset drops the persisted counter for a scope key (host/test maintenance).
func (q *QuotaStore) Reset(scope, key string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q == nil || !q.limits.Enabled() {
		return nil
	}
	if err := q.loadLocked(); err != nil {
		return err
	}
	if scope == "agent" {
		delete(q.data.Agents, key)
	} else {
		delete(q.data.Projects, key)
	}
	return q.saveLocked()
}

func (q *QuotaStore) counterLocked(m map[string]*quotaCounter, key string) *quotaCounter {
	c, ok := m[key]
	if !ok {
		c = &quotaCounter{Alerted: map[string]bool{}}
		m[key] = c
	}
	if c.Alerted == nil {
		c.Alerted = map[string]bool{}
	}
	return c
}

func checkQuotaAlerts(scope, key string, c *quotaCounter, tokenLimit, costLimit float64) []QuotaAlert {
	var alerts []QuotaAlert
	for _, axis := range []struct {
		name  string
		used  float64
		limit float64
	}{
		{"tokens", float64(c.Tokens), tokenLimit},
		{"cost_usd", c.CostUSD, costLimit},
	} {
		if axis.limit <= 0 {
			continue
		}
		pct := axis.used / axis.limit * 100
		// 100% dominates: when a jump crosses both thresholds, fire only
		// the 100% alert and mark 80% as already alerted.
		if pct >= 100 && !c.Alerted[axis.name+"_100"] {
			c.Alerted[axis.name+"_80"] = true
			c.Alerted[axis.name+"_100"] = true
			alerts = append(alerts, QuotaAlert{
				Scope: scope, Key: key, Axis: axis.name, Level: "limit_reached", Pct: pct,
				Used: axis.used, Limit: axis.limit,
				Detail: fmt.Sprintf("%s %s usage quota reached (%.0f%% of limit)", scope, axis.name, pct),
			})
			continue
		}
		if pct >= 80 && !c.Alerted[axis.name+"_80"] {
			c.Alerted[axis.name+"_80"] = true
			alerts = append(alerts, QuotaAlert{
				Scope: scope, Key: key, Axis: axis.name, Level: "warning", Pct: pct,
				Used: axis.used, Limit: axis.limit,
				Detail: fmt.Sprintf("%s %s usage at %.0f%% of quota — 80%% warning", scope, axis.name, pct),
			})
		}
	}
	return alerts
}

func (q *QuotaStore) loadLocked() error {
	if q.loaded {
		return nil
	}
	q.data = &quotaFile{Version: 1, Projects: map[string]*quotaCounter{}, Agents: map[string]*quotaCounter{}}
	q.loaded = true
	if q.path == "" {
		return nil
	}
	data, err := os.ReadFile(q.path) // #nosec G304 -- path is the host-configured quota file (state dir by default), not model input
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("quota store: read %s: %w", q.path, err)
	}
	var f quotaFile
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("quota store: parse %s: %w", q.path, err)
	}
	if f.Projects == nil {
		f.Projects = map[string]*quotaCounter{}
	}
	if f.Agents == nil {
		f.Agents = map[string]*quotaCounter{}
	}
	q.data = &f
	return nil
}

func (q *QuotaStore) saveLocked() error {
	if q.path == "" || q.data == nil {
		return nil
	}
	data, err := json.MarshalIndent(q.data, "", "  ")
	if err != nil {
		return fmt.Errorf("quota store: marshal: %w", err)
	}
	dir := filepath.Dir(q.path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("quota store: create dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".usage_quotas-*.tmp")
	if err != nil {
		return fmt.Errorf("quota store: create temp: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("quota store: write: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("quota store: chmod: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("quota store: close: %w", err)
	}
	if err := os.Rename(tmpName, q.path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("quota store: rename: %w", err)
	}
	return nil
}

// warnQuotaAlert delivers a quota alert to stderr (slog default) — the
// local-only default channel; TUI surfacing happens via the stream event
// the caller emits alongside this call.
func warnQuotaAlert(alert QuotaAlert) {
	slog.Warn("usage quota alert",
		"scope", alert.Scope, "key", alert.Key, "axis", alert.Axis,
		"level", alert.Level, "pct", alert.Pct, "detail", alert.Detail)
}
