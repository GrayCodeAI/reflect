package engine

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
	// QuotaWindow buckets the persisted project/agent counters into
	// epoch-aligned fixed windows of this length (see QuotaStore): usage
	// counts against the current window only and resets automatically
	// when the window rolls over. 0/unset = cumulative counters (the
	// pre-window behaviour). Only meaningful together with a quota
	// field above; a window alone enables nothing.
	QuotaWindow time.Duration `json:"quota_window,omitempty"`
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
		{"max_steps", l.MaxSteps},
		{"max_requests", l.MaxRequests},
		{"token_budget", l.TokenBudget},
		{"max_tool_calls", l.MaxToolCalls},
		{"max_turns", l.MaxTurns},
		{"max_continuations", l.MaxContinuations},
		{"project_token_quota", l.ProjectTokenQuota},
		{"agent_token_quota", l.AgentTokenQuota},
	} {
		if f.v < 0 {
			return fmt.Errorf("usage limits: %s must be >= 0 (0 = unlimited), got %d", f.name, f.v)
		}
	}
	if l.WallClock < 0 {
		return fmt.Errorf("usage limits: wall_clock must be >= 0 (0 = unlimited), got %s", l.WallClock)
	}
	if l.QuotaWindow < 0 {
		return fmt.Errorf("usage limits: quota_window must be >= 0 (0 = cumulative), got %s", l.QuotaWindow)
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

// QuotaEnabled reports whether any project/agent quota is set (windowed
// when QuotaWindow > 0, cumulative otherwise).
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

// BeginRun starts fresh per-run counters under the current limits. Spend is the
// session's absolute total, so it carries over and still trips.
func (b *UsageBudget) BeginRun() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.budget = NewAutonomousBudget(b.limits.AutonomousLimits())
	b.budget.SetCostUSD(b.lastCost)
	b.partial = ""
	b.startedAt = time.Now()
}

// Budget returns the underlying AutonomousBudget (the reused tracker).
func (b *UsageBudget) Budget() *AutonomousBudget {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.budget
}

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
// disables both, preserving the unlimited default. Each Stream is one run and
// starts with fresh per-run counters.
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
			Window: limits.QuotaWindow,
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
	ch <- StreamEvent{Type: "done", StopReason: StopUsageLimit}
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

// QuotaLimits are the soft ceilings for project/agent counters. With
// Window unset the counters are cumulative; with Window > 0 they are
// bucketed into epoch-aligned fixed windows of that length (see
// QuotaStore for bucketing/rotation semantics).
type QuotaLimits struct {
	ProjectTokens  int           `json:"project_token_quota,omitempty"`
	ProjectCostUSD float64       `json:"project_cost_quota_usd,omitempty"`
	AgentTokens    int           `json:"agent_token_quota,omitempty"`
	AgentCostUSD   float64       `json:"agent_cost_quota_usd,omitempty"`
	Window         time.Duration `json:"quota_window,omitempty"`
}

// Enabled reports whether any quota ceiling is configured.
func (l QuotaLimits) Enabled() bool {
	return l.ProjectTokens > 0 || l.ProjectCostUSD > 0 || l.AgentTokens > 0 || l.AgentCostUSD > 0
}

// QuotaAlert fires once per scope/axis/threshold crossing (80% warning,
// 100% limit_reached) per quota window: with windows enabled the same
// crossing fires again in the next window.
type QuotaAlert struct {
	Scope  string  // "project" or "agent"
	Key    string  // project path or agent type
	Axis   string  // "tokens" or "cost_usd"
	Level  string  // "warning" (80%) or "limit_reached" (100%)
	Pct    float64 // percent of quota consumed
	Used   float64
	Limit  float64
	Detail string
	// WindowStart is the UTC start of the window bucket the alert fired
	// in; zero for cumulative counters. Window is the configured quota
	// window (0 = cumulative).
	WindowStart time.Time
	Window      time.Duration
}

// quotaWindowCounter is one (scope, key, window bucket) counter. Alerted
// lives here so threshold dedupe is naturally per-window.
type quotaWindowCounter struct {
	Tokens   int             `json:"tokens"`
	CostUSD  float64         `json:"cost_usd"`
	Requests int             `json:"requests"`
	Alerted  map[string]bool `json:"alerted,omitempty"`
}

// quotaCounter is the persisted per-scope-key entry. The flat fields are
// the v1 shape and, in files written by this version, mirror the current
// window bucket (see syncCounterLocked) so older builds still see the
// current-window values; Windows holds the authoritative bucketed
// counters keyed by bucket-start Unix-nanos ("0" = cumulative bucket).
type quotaCounter struct {
	Tokens   int             `json:"tokens"`
	CostUSD  float64         `json:"cost_usd"`
	Requests int             `json:"requests"`
	Alerted  map[string]bool `json:"alerted,omitempty"`
	// WindowStart mirrors the current bucket start (Unix nanos, UTC);
	// 0 for cumulative counters.
	WindowStart int64                          `json:"window_start,omitempty"`
	Windows     map[string]*quotaWindowCounter `json:"windows,omitempty"`
}

// quotaFileVersion is the current persisted format. Version 1 files had
// only the flat cumulative fields; version 2 adds per-window buckets.
const quotaFileVersion = 2

type quotaFile struct {
	Version  int                      `json:"version"`
	Projects map[string]*quotaCounter `json:"projects,omitempty"`
	Agents   map[string]*quotaCounter `json:"agents,omitempty"`
}

// QuotaStore persists per-project (keyed by project path) and
// per-agent-type counters as local JSON. With limits.Window unset the
// counters are cumulative (pre-window behaviour, bucket "0"); with a
// window set, counters are keyed by (scope, key, window bucket) where a
// bucket is the epoch-aligned fixed window containing the current time,
// and rotation is automatic on read and write: once the clock passes a
// bucket boundary the next Record/Counter for a scope prunes its expired
// buckets and starts the new bucket at zero (alert state included, so
// alerts re-fire once per scope/axis/window). The quota file itself stays
// bounded to the current window: at the two persisting prune sites
// (Record via bucketLocked, and saveLocked via syncCounterLocked) each
// expired bucket is first archived as one JSON line to the sibling
// history file (<path>-history.jsonl, best-effort append) so its totals
// survive; the read-rotation prune in Counter is in-memory only and
// never archives (no writes on read). The store itself
// performs no network I/O; alert delivery is the caller's (TUI/stderr
// notice + audit log), with the pre-existing completion-notify webhook
// reusable by hosts that forward QuotaAlert details through
// notify.SendCompletion.
type QuotaStore struct {
	mu     sync.Mutex
	path   string
	limits QuotaLimits
	data   *quotaFile
	loaded bool
	now    func() time.Time
	// historyCompactWarned suppresses repeat quota-history compaction
	// warnings; guarded by mu (the persisting prune path serializes
	// every append/compaction), so at most one warning per store.
	historyCompactWarned bool
}

// DefaultQuotaPath returns the default persisted quota-counter location.
func DefaultQuotaPath() string {
	return filepath.Join(storage.StateDir(), "usage_quotas.json")
}

// DefaultQuotaHistoryPath returns the default quota-history file
// location: the sibling archive of expired quota buckets written next
// to DefaultQuotaPath.
func DefaultQuotaHistoryPath() string {
	return DefaultQuotaPath() + "-history.jsonl"
}

// NewQuotaStore creates a store over the JSON file at path. A disabled
// (all-zero) limit set records nothing and writes no file.
func NewQuotaStore(path string, limits QuotaLimits) *QuotaStore {
	return &QuotaStore{path: path, limits: limits, now: time.Now}
}

// NewQuotaStoreWithClock is NewQuotaStore with an injectable clock (tests
// and hosts that need deterministic window boundaries); nil means
// time.Now. The clock is consulted on every Record/Counter/load, so a
// single store rotates buckets as the returned time advances.
func NewQuotaStoreWithClock(path string, limits QuotaLimits, now func() time.Time) *QuotaStore {
	if now == nil {
		now = time.Now
	}
	return &QuotaStore{path: path, limits: limits, now: now}
}

func (q *QuotaStore) clockNow() time.Time {
	if q.now != nil {
		return q.now()
	}
	return time.Now()
}

func (q *QuotaStore) windowDuration() time.Duration {
	if q.limits.Window > 0 {
		return q.limits.Window
	}
	return 0
}

// quotaBucketStart returns the epoch-aligned bucket start (Unix nanos,
// UTC) containing now for the given window, or (0, zero time) for
// cumulative counters. Bucketing by Unix nanos keeps sub-second windows
// exact and makes every process agree on boundaries for a given clock.
func quotaBucketStart(now time.Time, window time.Duration) (int64, time.Time) {
	if window <= 0 {
		return 0, time.Time{}
	}
	w := int64(window)
	n := now.UnixNano()
	r := n % w
	if r < 0 {
		r += w
	}
	start := n - r
	return start, time.Unix(0, start).UTC()
}

// currentBucketLocked reports the bucket key ("0" for cumulative, else
// bucket-start Unix nanos as a decimal string), its start nanos, and its
// start time for the store's configured window at the current clock time.
func (q *QuotaStore) currentBucketLocked() (string, int64, time.Time) {
	window := q.windowDuration()
	if window <= 0 {
		return "0", 0, time.Time{}
	}
	start, startTime := quotaBucketStart(q.clockNow(), window)
	return strconv.FormatInt(start, 10), start, startTime
}

func cloneAlerted(m map[string]bool) map[string]bool {
	if len(m) == 0 {
		return map[string]bool{}
	}
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func quotaWindowCounterFromFlat(c *quotaCounter) *quotaWindowCounter {
	return &quotaWindowCounter{
		Tokens: c.Tokens, CostUSD: c.CostUSD, Requests: c.Requests,
		Alerted: cloneAlerted(c.Alerted),
	}
}

// normalizeCounterLocked seeds a loaded counter's bucket map from whichever
// persisted shape was loaded, applying the v1->v2 migration rules:
//   - no buckets (v1 cumulative file): the flat counters become the
//     current bucket's counters (bucket "0" when cumulative), alert
//     state included — pre-window usage therefore counts against the
//     first window instead of being forgiven or re-alerted;
//   - only the cumulative "0" bucket, now opened windowed: that bucket
//     migrates into the current window the same way;
//   - real buckets present but none current: nothing is seeded, so an
//     expired window never resurrects into the new one;
//   - real buckets present, opened cumulatively: bucket "0" is seeded
//     from the flat mirror (the last synced current window).
func normalizeCounterLocked(c *quotaCounter, bucketKey string) {
	if c == nil {
		return
	}
	if c.Windows == nil {
		c.Windows = map[string]*quotaWindowCounter{}
	}
	if len(c.Windows) == 0 {
		c.Windows[bucketKey] = quotaWindowCounterFromFlat(c)
		return
	}
	if _, ok := c.Windows[bucketKey]; ok {
		return
	}
	if bucketKey == "0" {
		c.Windows["0"] = quotaWindowCounterFromFlat(c)
		return
	}
	if legacy, ok := c.Windows["0"]; ok && len(c.Windows) == 1 {
		c.Windows[bucketKey] = legacy
		delete(c.Windows, "0")
	}
}

// QuotaHistoryRecord is one expired window bucket archived to the
// sibling history file (<quota path>-history.jsonl) before pruning, so
// per-window totals survive rotation instead of being discarded. It is
// the on-disk JSONL shape written by QuotaStore and read back (read-only)
// by ReadQuotaHistory.
type QuotaHistoryRecord struct {
	Scope       string   `json:"scope"`        // "project" or "agent"
	Key         string   `json:"key"`          // project path or agent type
	BucketStart int64    `json:"bucket_start"` // bucket-start Unix nanos (UTC); key of the pruned bucket
	Tokens      int      `json:"tokens"`
	CostUSD     float64  `json:"cost_usd"`
	Requests    int      `json:"requests"`
	AlertsFired []string `json:"alerts_fired"` // sorted alert keys that fired in the bucket
}

// quotaHistoryRecord is the pre-export internal name for
// QuotaHistoryRecord (writer code and existing tests use it).
type quotaHistoryRecord = QuotaHistoryRecord

// BucketStartTime returns the bucket start as a UTC time.
func (r QuotaHistoryRecord) BucketStartTime() time.Time {
	return time.Unix(0, r.BucketStart).UTC()
}

// quotaHistoryPath returns the sibling history file path, or "" for
// in-memory stores (no path configured — nothing is archived).
func (q *QuotaStore) quotaHistoryPath() string {
	if q == nil || q.path == "" {
		return ""
	}
	return q.path + "-history.jsonl"
}

// pruneExpiredLocked deletes every bucket of c except keepKey. It is the
// single persisting prune site: called from bucketLocked (Record) and
// syncCounterLocked (saveLocked). Each expired bucket (except the
// cumulative "0" bucket, which never archives) is appended to the
// history file before deletion; archive failure is logged and pruning
// continues (best-effort history, never gating Record). The read path
// in Counter deliberately does NOT call this — reads never write.
func (q *QuotaStore) pruneExpiredLocked(scope, key string, c *quotaCounter, keepKey string) {
	if q == nil || c == nil || q.windowDuration() <= 0 {
		return
	}
	expired := make([]string, 0, len(c.Windows))
	for k := range c.Windows {
		if k != keepKey {
			expired = append(expired, k)
		}
	}
	if len(expired) == 0 {
		return
	}
	sort.Strings(expired)
	var records []quotaHistoryRecord
	for _, k := range expired {
		if k != "0" {
			if start, err := strconv.ParseInt(k, 10, 64); err == nil {
				b := c.Windows[k]
				rec := quotaHistoryRecord{
					Scope: scope, Key: key, BucketStart: start,
					AlertsFired: []string{},
				}
				if b != nil {
					rec.Tokens, rec.CostUSD, rec.Requests = b.Tokens, b.CostUSD, b.Requests
					for name, fired := range b.Alerted {
						if fired {
							rec.AlertsFired = append(rec.AlertsFired, name)
						}
					}
					sort.Strings(rec.AlertsFired)
				}
				records = append(records, rec)
			}
		}
	}
	if len(records) > 0 {
		if err := q.appendQuotaHistoryLocked(records); err != nil {
			slog.Warn("usage quota: archive expired buckets failed (continuing)", "path", q.quotaHistoryPath(), "error", err)
		}
	}
	for _, k := range expired {
		delete(c.Windows, k)
	}
}

// appendQuotaHistoryLocked appends one bounded JSONL write (all lines in
// a single Write call, O_APPEND) to the history file, then tail-compacts
// it when the valid-record count exceeds QuotaHistoryRetainedRecords.
// Compaction runs only here — the persisting prune path, under the store
// lock — never on a read: ReadQuotaHistory stays a pure reader and its
// parser is unchanged. Compaction failure is non-fatal (the appended
// records stay in place, one warning per store) and is not returned; the
// caller handles an append failure as non-fatal.
func (q *QuotaStore) appendQuotaHistoryLocked(records []quotaHistoryRecord) error {
	path := q.quotaHistoryPath()
	if path == "" {
		return nil
	}
	var buf []byte
	for _, rec := range records {
		line, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("quota history: marshal: %w", err)
		}
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("quota history: create dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- path derived from the host-configured quota file
	if err != nil {
		return fmt.Errorf("quota history: open: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("quota history: chmod: %w", err)
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return fmt.Errorf("quota history: write: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("quota history: close: %w", err)
	}
	q.maybeCompactQuotaHistoryLocked(path)
	return nil
}

// maybeCompactQuotaHistoryLocked tail-compacts the history file at path
// when it holds more than QuotaHistoryRetainedRecords valid records.
// The caller must hold q.mu (appendQuotaHistoryLocked is only called
// from the persisting prune path under the lock, so compaction never
// races a writer append). Failure is swallowed after a single warning
// per store: the history file simply stays uncompacted until a later
// append succeeds at it.
func (q *QuotaStore) maybeCompactQuotaHistoryLocked(path string) {
	if path == "" {
		return
	}
	if _, err := compactQuotaHistoryFile(path, QuotaHistoryRetainedRecords); err != nil && !q.historyCompactWarned {
		q.historyCompactWarned = true
		slog.Warn("usage quota: quota-history compaction failed (continuing)", "path", path, "error", err)
	}
}

// compactQuotaHistoryFile rewrites path keeping only the last keep valid
// records (in file order) when the file holds more than keep valid
// records, and reports whether a rewrite happened. Validity is exactly
// the reader's: a line counts only when it is not oversize, parses as
// JSON, and passes validQuotaHistoryRecord; blank, malformed, oversize,
// and structurally invalid lines are dropped on rewrite. When the valid
// count is at or under keep the file is left byte-identical and the
// result is (false, nil). The rewrite goes to a 0600 temp file in the
// same directory and is renamed over path, so a concurrent reader keeps
// the old inode. On any failure the original file is untouched.
func compactQuotaHistoryFile(path string, keep int) (bool, error) {
	if keep <= 0 {
		keep = QuotaHistoryRetainedRecords
	}
	f, err := os.Open(path) // #nosec G304 -- path derived from the host-configured quota file
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("quota history: compact open %s: %w", path, err)
	}
	ring := make([][]byte, keep)
	next, filled, valid := 0, 0, 0
	reader := bufio.NewReaderSize(f, 32*1024)
	for {
		line, oversize, rerr := readQuotaHistoryLine(reader)
		if !oversize && len(bytes.TrimSpace(line)) > 0 {
			var rec QuotaHistoryRecord
			if jsonErr := json.Unmarshal(line, &rec); jsonErr == nil && validQuotaHistoryRecord(rec) {
				ring[next] = append([]byte(nil), line...)
				next = (next + 1) % keep
				if filled < keep {
					filled++
				}
				valid++
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return false, fmt.Errorf("quota history: compact read %s: %w", path, rerr)
		}
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("quota history: compact close %s: %w", path, err)
	}
	if valid <= keep {
		return false, nil
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".quota-history-compact-*.tmp")
	if err != nil {
		return false, fmt.Errorf("quota history: compact create temp: %w", err)
	}
	tmpName := tmp.Name()
	for i := 0; i < filled; i++ {
		line := ring[(next+i)%keep]
		if _, err := tmp.Write(line); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return false, fmt.Errorf("quota history: compact write: %w", err)
		}
		if _, err := tmp.Write([]byte{'\n'}); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return false, fmt.Errorf("quota history: compact write: %w", err)
		}
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("quota history: compact chmod: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("quota history: compact close temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("quota history: compact rename: %w", err)
	}
	return true, nil
}

// Bounds for quota-history readback, mirroring the classifier-audit
// history bounds: a non-positive limit means the default, oversized
// requests are capped so a huge history file cannot flood a caller.
const (
	DefaultQuotaHistoryLimit = 50
	MaxQuotaHistoryLimit     = 500

	// QuotaHistoryRetainedRecords caps the valid records kept in the
	// on-disk history file: the persisting prune path tail-compacts the
	// file (under the store lock) to the last this-many valid records
	// whenever an append pushes it past the cap. The value is 20x the
	// reader maximum (MaxQuotaHistoryLimit = 500, itself 10x the
	// 50-record default), so compaction only ever discards records no
	// reader could return, while writer growth stays bounded to roughly
	// 10k short JSON lines (on the order of 1–2 MiB). Reads never
	// compact; see compactQuotaHistoryFile.
	QuotaHistoryRetainedRecords = 10_000

	// maxQuotaHistoryLineBytes caps one JSONL line held in memory;
	// longer lines are drained and skipped as malformed. Real
	// records are well under 1 KiB.
	maxQuotaHistoryLineBytes = 64 * 1024
)

// boundQuotaHistoryLimit resolves a requested history bound.
func boundQuotaHistoryLimit(limit int) int {
	if limit <= 0 {
		return DefaultQuotaHistoryLimit
	}
	if limit > MaxQuotaHistoryLimit {
		return MaxQuotaHistoryLimit
	}
	return limit
}

// validQuotaHistoryRecord reports whether a parsed line is a record
// the writer could have archived: a known scope, a non-empty key, a
// positive bucket start (the cumulative "0" bucket never archives),
// and non-negative counters. Anything else is malformed and skipped.
func validQuotaHistoryRecord(rec QuotaHistoryRecord) bool {
	if rec.Scope != "project" && rec.Scope != "agent" {
		return false
	}
	if rec.Key == "" || rec.BucketStart <= 0 {
		return false
	}
	if rec.Tokens < 0 || rec.Requests < 0 || rec.CostUSD < 0 {
		return false
	}
	return true
}

// readQuotaHistoryLine reads one line (without its trailing newline)
// from r. A line longer than maxQuotaHistoryLineBytes is drained and
// reported oversize so the caller can skip it without losing the
// following lines. err is io.EOF when the line ended at EOF (the
// returned line may still hold the final unterminated line's bytes).
func readQuotaHistoryLine(r *bufio.Reader) (line []byte, oversize bool, err error) {
	var buf []byte
	for {
		frag, rerr := r.ReadSlice('\n')
		if len(frag) > 0 && !oversize {
			if len(buf)+len(frag) > maxQuotaHistoryLineBytes {
				oversize = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		switch {
		case rerr == nil:
			return bytes.TrimRight(buf, "\r\n"), oversize, nil
		case errors.Is(rerr, bufio.ErrBufferFull):
			continue
		case errors.Is(rerr, io.EOF):
			return bytes.TrimRight(buf, "\r\n"), oversize, io.EOF
		default:
			return buf, oversize, rerr
		}
	}
}

// ReadQuotaHistory reads the quota-history JSONL file at path and
// returns the most recent valid records in file (archive) order,
// bounded by limit (see boundQuotaHistoryLimit for the default/cap).
// Blank lines, oversize lines, malformed JSON, and structurally
// invalid records are skipped, never surfaced. A missing file (or an
// empty path, as for in-memory stores) is empty history, not an
// error: it returns (nil, nil). Reads never write, rotate, or prune
// anything. A mid-read failure returns the records parsed so far
// alongside the error.
func ReadQuotaHistory(path string, limit int) ([]QuotaHistoryRecord, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	limit = boundQuotaHistoryLimit(limit)
	f, err := os.Open(path) // #nosec G304 -- path is the host-configured history file (state dir by default), read-only here
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("quota history: read %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var out []QuotaHistoryRecord
	reader := bufio.NewReaderSize(f, 32*1024)
	for {
		line, oversize, rerr := readQuotaHistoryLine(reader)
		if !oversize && len(bytes.TrimSpace(line)) > 0 {
			var rec QuotaHistoryRecord
			if jsonErr := json.Unmarshal(line, &rec); jsonErr == nil && validQuotaHistoryRecord(rec) {
				if rec.AlertsFired == nil {
					rec.AlertsFired = []string{}
				}
				if len(out) < limit {
					out = append(out, rec)
				} else {
					copy(out, out[1:])
					out[len(out)-1] = rec
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return out, fmt.Errorf("quota history: read %s: %w", path, rerr)
		}
	}
	return out, nil
}

// bucketLocked returns the counter's bucket for bucketKey, creating it
// when absent. With windows enabled it first prunes every other bucket
// (rotation on write, persisting — expired buckets are archived to the
// history file first; see pruneExpiredLocked), alert state with them,
// so thresholds can fire again in the new window.
func (q *QuotaStore) bucketLocked(scope, key string, c *quotaCounter, bucketKey string) *quotaWindowCounter {
	if c.Windows == nil {
		c.Windows = map[string]*quotaWindowCounter{}
	}
	q.pruneExpiredLocked(scope, key, c, bucketKey)
	b, ok := c.Windows[bucketKey]
	if !ok {
		b = &quotaWindowCounter{}
		c.Windows[bucketKey] = b
	}
	if b.Alerted == nil {
		b.Alerted = map[string]bool{}
	}
	return b
}

// syncCounterLocked mirrors the current bucket into the flat v1 fields
// (and prunes expired buckets when windowed, archiving them first via
// pruneExpiredLocked — the second persisting prune site) before
// persisting, so the file stays readable by older builds as "current
// window values". Buckets already pruned by bucketLocked in the same
// Record are gone, so nothing double-archives.
func (q *QuotaStore) syncCounterLocked(scope, key string, c *quotaCounter, bucketKey string, bucketStart int64) {
	if c == nil {
		return
	}
	q.pruneExpiredLocked(scope, key, c, bucketKey)
	b := c.Windows[bucketKey]
	if b == nil {
		c.Tokens, c.CostUSD, c.Requests = 0, 0, 0
		c.Alerted = nil
		c.WindowStart = bucketStart
		return
	}
	c.Tokens, c.CostUSD, c.Requests = b.Tokens, b.CostUSD, b.Requests
	c.Alerted = b.Alerted
	c.WindowStart = bucketStart
}

// Limits returns the configured quota ceilings.
func (q *QuotaStore) Limits() QuotaLimits { return q.limits }

// Record adds one request's usage to the current window bucket of the
// project (and agent, when agentType is the subagent type from
// UsageAttribution) counters, persists them, and returns any threshold
// alerts newly crossed in this window. Crossing into a new window
// rotates the affected counters to the new bucket before adding. With
// quotas disabled it is a no-op (no file write).
func (q *QuotaStore) Record(projectPath, agentType string, tokens int, costUSD float64) ([]QuotaAlert, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q == nil || !q.limits.Enabled() {
		return nil, nil
	}
	if err := q.loadLocked(); err != nil {
		return nil, err
	}
	bucketKey, _, bucketStart := q.currentBucketLocked()
	window := q.windowDuration()
	var alerts []QuotaAlert
	if strings.TrimSpace(projectPath) != "" {
		c := q.counterLocked(q.data.Projects, projectPath)
		b := q.bucketLocked("project", projectPath, c, bucketKey)
		b.Tokens += tokens
		b.CostUSD += costUSD
		b.Requests++
		alerts = append(alerts, checkQuotaAlerts("project", projectPath, b, float64(q.limits.ProjectTokens), q.limits.ProjectCostUSD, bucketStart, window)...)
	}
	if strings.TrimSpace(agentType) != "" {
		c := q.counterLocked(q.data.Agents, agentType)
		b := q.bucketLocked("agent", agentType, c, bucketKey)
		b.Tokens += tokens
		b.CostUSD += costUSD
		b.Requests++
		alerts = append(alerts, checkQuotaAlerts("agent", agentType, b, float64(q.limits.AgentTokens), q.limits.AgentCostUSD, bucketStart, window)...)
	}
	if err := q.saveLocked(); err != nil {
		return alerts, err
	}
	return alerts, nil
}

// Counter returns a copy of the current window bucket's counter for a
// scope key (the cumulative counter when windows are disabled; the flat
// fields and WindowStart mirror that bucket). Reading rotates lazily:
// if the persisted buckets all belong to expired windows, the current
// bucket is empty and Counter reports false (in memory only — nothing
// is written until the next Record/Reset). It reports false likewise
// when the scope key has no persisted counter at all.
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
	bucketKey, bucketStart, _ := q.currentBucketLocked()
	// Read-rotation: in-memory only, never archives and never writes —
	// persisting prune sites (pruneExpiredLocked) own the history file.
	if q.windowDuration() > 0 {
		for k := range c.Windows {
			if k != bucketKey {
				delete(c.Windows, k)
			}
		}
	}
	b, ok := c.Windows[bucketKey]
	if !ok || b == nil {
		return quotaCounter{}, false
	}
	cp := quotaCounter{
		Tokens: b.Tokens, CostUSD: b.CostUSD, Requests: b.Requests,
		Alerted: cloneAlerted(b.Alerted), WindowStart: bucketStart,
		Windows: map[string]*quotaWindowCounter{
			bucketKey: {Tokens: b.Tokens, CostUSD: b.CostUSD, Requests: b.Requests, Alerted: cloneAlerted(b.Alerted)},
		},
	}
	return cp, true
}

// Reset drops the persisted counter for a scope key in every window
// bucket (host/test maintenance).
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
		c = &quotaCounter{Alerted: map[string]bool{}, Windows: map[string]*quotaWindowCounter{}}
		m[key] = c
	}
	if c.Alerted == nil {
		c.Alerted = map[string]bool{}
	}
	if c.Windows == nil {
		c.Windows = map[string]*quotaWindowCounter{}
	}
	return c
}

func checkQuotaAlerts(scope, key string, c *quotaWindowCounter, tokenLimit, costLimit float64, windowStart time.Time, window time.Duration) []QuotaAlert {
	var alerts []QuotaAlert
	windowSuffix := ""
	if window > 0 {
		windowSuffix = fmt.Sprintf(" (window starting %s)", windowStart.Format(time.RFC3339))
	}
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
				Detail:      fmt.Sprintf("%s %s usage quota reached (%.0f%% of limit)%s", scope, axis.name, pct, windowSuffix),
				WindowStart: windowStart, Window: window,
			})
			continue
		}
		if pct >= 80 && !c.Alerted[axis.name+"_80"] {
			c.Alerted[axis.name+"_80"] = true
			alerts = append(alerts, QuotaAlert{
				Scope: scope, Key: key, Axis: axis.name, Level: "warning", Pct: pct,
				Used: axis.used, Limit: axis.limit,
				Detail:      fmt.Sprintf("%s %s usage at %.0f%% of quota — 80%% warning%s", scope, axis.name, pct, windowSuffix),
				WindowStart: windowStart, Window: window,
			})
		}
	}
	return alerts
}

func (q *QuotaStore) loadLocked() error {
	if q.loaded {
		return nil
	}
	q.data = &quotaFile{Version: quotaFileVersion, Projects: map[string]*quotaCounter{}, Agents: map[string]*quotaCounter{}}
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
	if f.Version > quotaFileVersion {
		return fmt.Errorf("quota store: %s has unsupported version %d (newest supported %d)", q.path, f.Version, quotaFileVersion)
	}
	if f.Projects == nil {
		f.Projects = map[string]*quotaCounter{}
	}
	if f.Agents == nil {
		f.Agents = map[string]*quotaCounter{}
	}
	// Migrate v1 (and cumulative-bucket) counters into bucketed form;
	// see normalizeCounterLocked for the rules. The file itself is only
	// rewritten (as version 2) on the next Record/Reset.
	bucketKey, _, _ := q.currentBucketLocked()
	for _, c := range f.Projects {
		normalizeCounterLocked(c, bucketKey)
	}
	for _, c := range f.Agents {
		normalizeCounterLocked(c, bucketKey)
	}
	q.data = &f
	return nil
}

func (q *QuotaStore) saveLocked() error {
	if q.path == "" || q.data == nil {
		return nil
	}
	q.data.Version = quotaFileVersion
	bucketKey, bucketStart, _ := q.currentBucketLocked()
	// Sorted keys keep history appends deterministic across counters.
	projectKeys := make([]string, 0, len(q.data.Projects))
	for k := range q.data.Projects {
		projectKeys = append(projectKeys, k)
	}
	sort.Strings(projectKeys)
	for _, k := range projectKeys {
		q.syncCounterLocked("project", k, q.data.Projects[k], bucketKey, bucketStart)
	}
	agentKeys := make([]string, 0, len(q.data.Agents))
	for k := range q.data.Agents {
		agentKeys = append(agentKeys, k)
	}
	sort.Strings(agentKeys)
	for _, k := range agentKeys {
		q.syncCounterLocked("agent", k, q.data.Agents[k], bucketKey, bucketStart)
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
	args := []any{
		"scope", alert.Scope, "key", alert.Key, "axis", alert.Axis,
		"level", alert.Level, "pct", alert.Pct, "detail", alert.Detail,
	}
	if alert.Window > 0 {
		args = append(args, "window", alert.Window.String(), "window_start", alert.WindowStart.Format(time.RFC3339))
	}
	slog.Warn("usage quota alert", args...)
}
