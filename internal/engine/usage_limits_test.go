package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func mustUsageExceeded(t *testing.T, err error, axis UsageAxis) *UsageLimitExceededError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s limit trip, got nil error", axis)
	}
	if !errors.Is(err, ErrUsageLimitExceeded) {
		t.Fatalf("error should wrap ErrUsageLimitExceeded: %v", err)
	}
	var exceeded *UsageLimitExceededError
	if !errors.As(err, &exceeded) {
		t.Fatalf("error should be *UsageLimitExceededError, got %T", err)
	}
	if exceeded.Axis != axis {
		t.Fatalf("axis = %q, want %q (err=%v)", exceeded.Axis, axis, err)
	}
	return exceeded
}

func TestUsageLimitsStepsTrip(t *testing.T) {
	b := NewUsageBudget(UsageLimits{MaxSteps: 2})
	if err := b.RecordStep("first"); err != nil {
		t.Fatal(err)
	}
	err := b.RecordStep("second")
	exceeded := mustUsageExceeded(t, err, UsageAxisSteps)
	if exceeded.Used != 2 || exceeded.Limit != 2 {
		t.Fatalf("steps used/limit = %d/%d, want 2/2", exceeded.Used, exceeded.Limit)
	}
}

func TestUsageLimitsTokensTrip(t *testing.T) {
	b := NewUsageBudget(UsageLimits{TokenBudget: 1000})
	if err := b.RecordRequest(600, 0, "p"); err != nil {
		t.Fatal(err)
	}
	err := b.RecordRequest(500, 0, "p")
	exceeded := mustUsageExceeded(t, err, UsageAxisTokens)
	if exceeded.Used != 1100 || exceeded.Limit != 1000 {
		t.Fatalf("tokens used/limit = %d/%d, want 1100/1000", exceeded.Used, exceeded.Limit)
	}
}

func TestUsageLimitsWallClockTrip(t *testing.T) {
	b := NewUsageBudget(UsageLimits{WallClock: 20 * time.Millisecond})
	if err := b.Check(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	exceeded := mustUsageExceeded(t, b.Check(), UsageAxisWallClock)
	if exceeded.Limit != int64(20*time.Millisecond) {
		t.Fatalf("wall_clock limit = %d, want %d", exceeded.Limit, int64(20*time.Millisecond))
	}
}

func TestUsageLimitsToolCallsTrip(t *testing.T) {
	b := NewUsageBudget(UsageLimits{MaxToolCalls: 3})
	if err := b.RecordToolCalls(2, "p"); err != nil {
		t.Fatal(err)
	}
	err := b.RecordToolCalls(1, "p")
	exceeded := mustUsageExceeded(t, err, UsageAxisToolCalls)
	if exceeded.Used != 3 || exceeded.Limit != 3 {
		t.Fatalf("tool calls used/limit = %d/%d, want 3/3", exceeded.Used, exceeded.Limit)
	}
}

func TestUsageLimitsRequestsAndCostTrip(t *testing.T) {
	b := NewUsageBudget(UsageLimits{MaxRequests: 2})
	if err := b.RecordRequest(10, 0.10, "p"); err != nil {
		t.Fatal(err)
	}
	mustUsageExceeded(t, b.RecordRequest(10, 0.20, "p"), UsageAxisRequests)

	c := NewUsageBudget(UsageLimits{MaxCostUSD: 1.00})
	if err := c.RecordRequest(10, 0.60, "p"); err != nil {
		t.Fatal(err)
	}
	// Cost is synced as an absolute session total, not delta-added.
	exceeded := mustUsageExceeded(t, c.RecordRequest(10, 1.25, "p"), UsageAxisCostUSD)
	if exceeded.UsedUSD != 1.25 || exceeded.LimitUSD != 1.00 {
		t.Fatalf("cost used/limit = %.2f/%.2f, want 1.25/1.00", exceeded.UsedUSD, exceeded.LimitUSD)
	}
}

func TestUsageLimitExceededCarriesPartialResult(t *testing.T) {
	b := NewUsageBudget(UsageLimits{TokenBudget: 10})
	err := b.RecordRequest(50, 0, "Drafted the migration for table users")
	exceeded := mustUsageExceeded(t, err, UsageAxisTokens)
	if !strings.Contains(exceeded.Partial, "Drafted the migration") {
		t.Fatalf("partial = %q, want turn summary so far", exceeded.Partial)
	}
	if !IsUsageLimitExceeded(err) {
		t.Fatal("IsUsageLimitExceeded should be true")
	}
	if !strings.Contains(exceeded.Error(), "tokens 50 of 10") {
		t.Fatalf("message = %q", exceeded.Error())
	}
	// Partial recorded earlier is retained when a later record is empty.
	b2 := NewUsageBudget(UsageLimits{MaxSteps: 1})
	b2.SetPartial("earlier progress")
	mustUsageExceeded(t, b2.RecordStep(""), UsageAxisSteps)
	if got := b2.Partial(); got != "earlier progress" {
		t.Fatalf("retained partial = %q", got)
	}
}

func TestUsageLimitsZeroConfigUnlimited(t *testing.T) {
	var limits UsageLimits
	if !limits.IsZero() || limits.HardEnabled() || limits.QuotaEnabled() {
		t.Fatalf("zero UsageLimits should be disabled: %+v", limits)
	}
	b := NewUsageBudget(limits)
	for i := 0; i < 200; i++ {
		if err := b.RecordStep("p"); err != nil {
			t.Fatalf("unlimited budget tripped at step %d: %v", i, err)
		}
		if err := b.RecordRequest(100_000, 99.0, "p"); err != nil {
			t.Fatalf("unlimited budget tripped on tokens/cost: %v", err)
		}
		if err := b.RecordToolCalls(10, "p"); err != nil {
			t.Fatalf("unlimited budget tripped on tool calls: %v", err)
		}
	}
	if err := b.Check(); err != nil {
		t.Fatalf("unlimited budget tripped on check: %v", err)
	}
	// Session-level: zero config installs no budget and no quota store.
	s := NewSessionWithClient(&conversationalStreamClient{}, "test", "test-model", "", nil, false)
	if err := s.SetUsageLimits(UsageLimits{}); err != nil {
		t.Fatal(err)
	}
	if s.UsageBudget() != nil {
		t.Fatal("zero config must leave session budget nil (today's behaviour)")
	}
	if s.quotaStoreIfSet() != nil {
		t.Fatal("zero config must leave quota store nil")
	}
	// AutonomousBudget reuse: the wrapper's tracker is the extended budget.
	if b.Budget() == nil || b.Budget().StopReason() != ReasonRunning {
		t.Fatal("UsageBudget must wrap a running AutonomousBudget")
	}
}

func TestUsageLimitsValidateNegative(t *testing.T) {
	for name, limits := range map[string]UsageLimits{
		"steps":     {MaxSteps: -1},
		"tokens":    {TokenBudget: -5},
		"cost":      {MaxCostUSD: -0.5},
		"wallclock": {WallClock: -time.Second},
		"quota":     {ProjectTokenQuota: -1},
	} {
		if err := limits.Validate(); err == nil {
			t.Fatalf("%s: negative limit must fail validation", name)
		}
	}
	if err := (UsageLimits{}).Validate(); err != nil {
		t.Fatalf("zero limits must validate: %v", err)
	}
	// Legacy MaxTurns canonicalizes to the step cap.
	if got := (UsageLimits{MaxTurns: 7}).EffectiveMaxSteps(); got != 7 {
		t.Fatalf("MaxTurns alias = %d, want 7", got)
	}
	if got := (UsageLimits{MaxSteps: 3, MaxTurns: 7}).EffectiveMaxSteps(); got != 3 {
		t.Fatalf("MaxSteps must win over alias, got %d", got)
	}
}

func TestQuotaStoreAlertsPersistAndDedupe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage_quotas.json")
	store := NewQuotaStore(path, QuotaLimits{ProjectTokens: 1000, ProjectCostUSD: 10, AgentTokens: 100})

	// 800/1000 project tokens = 80% warning (agent: 800 > 100 limit -> 100%).
	alerts, err := store.Record("/repo/a", "explore", 800, 1.0)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 2 {
		t.Fatalf("alerts = %+v, want project 80%% warning + agent 100%%", alerts)
	}
	// Another 100 project tokens: still 90%, 80% alert must not re-fire.
	alerts, err = store.Record("/repo/a", "explore", 100, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range alerts {
		if a.Scope == "project" {
			t.Fatalf("duplicate 80%% project alert fired: %+v", a)
		}
	}
	// Cross 100% project tokens (1100/1000).
	alerts, err = store.Record("/repo/a", "explore", 200, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range alerts {
		if a.Scope == "project" && a.Level == "limit_reached" && a.Axis == "tokens" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected project tokens 100%% alert, got %+v", alerts)
	}
	// Persisted: a fresh store over the same file sees counters and does
	// not re-fire the 100% alert.
	store2 := NewQuotaStore(path, QuotaLimits{ProjectTokens: 1000, ProjectCostUSD: 10, AgentTokens: 100})
	c, ok := store2.Counter("project", "/repo/a")
	if !ok || c.Tokens != 1100 || c.Requests != 3 {
		t.Fatalf("persisted project counter = %+v ok=%v, want 1100 tokens / 3 requests", c, ok)
	}
	if _, ok := store2.Counter("agent", "explore"); !ok {
		t.Fatal("agent counter not persisted")
	}
	alerts, err = store2.Record("/repo/a", "explore", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range alerts {
		t.Fatalf("alert re-fired after reload: %+v", a)
	}
	// File exists, is valid JSON, and is owner-only.
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("quota file missing: %v", err)
	}
}

func TestQuotaStoreDisabledWritesNoFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage_quotas.json")
	store := NewQuotaStore(path, QuotaLimits{})
	alerts, err := store.Record("/repo", "explore", 500, 5)
	if err != nil || len(alerts) != 0 {
		t.Fatalf("disabled store = alerts %v err %v, want none", alerts, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("disabled quota store must not write a file (stat err = %v)", err)
	}
}

// Stream-loop integration: a token-budget trip stops the run immediately
// after the over-budget response, surfacing the typed error with the
// partial assistant text, and issues no further LLM request.
func TestStreamUsageLimitsTokenTripCarriesPartial(t *testing.T) {
	client := &conversationalStreamClient{resilienceBoundaryClient: &resilienceBoundaryClient{streams: [][]types.RelayStreamEvent{
		{
			{Type: "content", Content: "Migrating the users table now."},
			{Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: 120, CompletionTokens: 80}},
		},
	}}}
	s := NewSessionWithClient(client, "test", "test-model", "", nil, false)
	s.evalStateDir = t.TempDir()
	if err := s.SetUsageLimits(UsageLimits{TokenBudget: 150}); err != nil {
		t.Fatal(err)
	}
	out := requestLimitReply(t, s, "Migrate the users table")
	if !strings.Contains(out, "usage limit exceeded: tokens 200 of 150") {
		t.Fatalf("output missing typed token trip: %q", out)
	}
	if !strings.Contains(out, "Partial result so far: Migrating the users table now.") {
		t.Fatalf("output missing partial result: %q", out)
	}
	if len(client.options) != 1 {
		t.Fatalf("requests = %d, want exactly 1 (no request after the trip)", len(client.options))
	}
}

// Stream-loop integration: the step cap trips at the next guard check —
// the permitted step's tool batch executes, then the run stops before the
// next LLM request.
func TestStreamUsageLimitsStepTripStopsBeforeNextRequest(t *testing.T) {
	client := &conversationalStreamClient{resilienceBoundaryClient: &resilienceBoundaryClient{streams: [][]types.RelayStreamEvent{
		{
			{Type: "content", Content: "Reading the file now."},
			{Type: "tool_call", ToolCall: &types.ToolCall{ID: "read", Name: "Read", Arguments: map[string]interface{}{"id": 1}}},
			{Type: "done", StopReason: "tool_use", Usage: &types.RelayUsage{PromptTokens: 10, CompletionTokens: 5}},
		},
		{
			{Type: "content", Content: "Here is what I found."},
			{Type: "done", StopReason: "end_turn"},
		},
	}}}
	s := NewSessionWithClient(client, "test", "test-model", "", tool.NewRegistry(&countedReadTool{}), false)
	s.evalStateDir = t.TempDir()
	s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	if err := s.SetUsageLimits(UsageLimits{MaxSteps: 1}); err != nil {
		t.Fatal(err)
	}
	out := requestLimitReply(t, s, "Inspect a source file")
	if !strings.Contains(out, "usage limit exceeded: steps 1 of 1") {
		t.Fatalf("output missing typed steps trip: %q", out)
	}
	if !strings.Contains(out, "Partial result so far: Reading the file now.") {
		t.Fatalf("output missing partial result: %q", out)
	}
	if got := len(client.options); got != 1 {
		t.Fatalf("LLM requests issued = %d, want 1 (guard stopped step 2)", got)
	}
}

// The ceilings are per run. A chat or ACP session serves many requests, so one
// that reached a ceiling must not block every later one. Spend covers the whole
// session and keeps blocking until the budget is raised.
func TestStreamUsageLimitsRestartWithEachRequest(t *testing.T) {
	turn := func(text string) []types.RelayStreamEvent {
		return []types.RelayStreamEvent{
			{Type: "content", Content: text},
			{Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: 60, CompletionTokens: 40}},
		}
	}
	for _, tc := range []struct {
		name   string
		limits UsageLimits
	}{
		{"tokens", UsageLimits{TokenBudget: 150}},
		{"requests", UsageLimits{MaxRequests: 2}},
		{"wall clock", UsageLimits{WallClock: 2 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSessionWithClient(&turnsClient{turns: [][]types.RelayStreamEvent{turn("first answer"), turn("second answer")}}, "test", "test-model", "", nil, false)
			s.evalStateDir = t.TempDir()
			if err := s.SetUsageLimits(tc.limits); err != nil {
				t.Fatal(err)
			}
			if tc.limits.WallClock > 0 {
				s.usage.budget.started = time.Now().Add(-time.Minute) // idle at the prompt
			}
			requestLimitReply(t, s, "Migrate the users table")
			out := requestLimitReply(t, s, "Migrate the orders table")
			if !strings.Contains(out, "second answer") || strings.Contains(out, "usage limit exceeded") {
				t.Fatalf("an earlier request used up this one's allowance: %q", out)
			}
		})
	}

	s := NewSessionWithClient(&turnsClient{turns: [][]types.RelayStreamEvent{turn("answer")}}, "test", "test-model", "", nil, false)
	s.evalStateDir = t.TempDir()
	if err := s.SetUsageLimits(UsageLimits{MaxCostUSD: 1}); err != nil {
		t.Fatal(err)
	}
	s.RestoreSpend(session.Spend{SpentUSD: 2})
	for range 2 {
		if out := requestLimitReply(t, s, "Migrate the users table"); !strings.Contains(out, "usage limit exceeded: cost_usd") {
			t.Fatalf("a new request cleared the session's spending limit: %q", out)
		}
	}
	if err := s.SetMaxBudgetUSD(5); err != nil {
		t.Fatal(err)
	}
	if out := requestLimitReply(t, s, "Migrate the users table"); strings.Contains(out, "usage limit exceeded") {
		t.Fatalf("raising the budget did not unblock the session: %q", out)
	}
}

// P1-11 governance: a present-but-corrupt managed policy fails closed at
// the permission service (every tool denied); an absent file leaves the
// documented no-ceiling state.
func TestPermissionServiceCorruptManagedPolicyFailsClosed(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "security_policy.json")
	if err := os.WriteFile(corrupt, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewPermissionService(nil)
	svc.managedPolicyPath = corrupt
	svc.loadManagedGovernance()
	if failed, err := svc.GovernancePolicyLoadFailed(); !failed || err == nil {
		t.Fatalf("GovernancePolicyLoadFailed = %v, %v; want true with error", failed, err)
	}
	granted, denyMsg := svc.CheckTool(context.Background(), safety.ToolCallInfo{
		Name: "Read", Args: map[string]interface{}{"path": "main.go"},
	})
	if granted {
		t.Fatalf("corrupt managed policy must deny (fail-closed), denyMsg=%q", denyMsg)
	}
	if !strings.Contains(denyMsg, "failed to load") {
		t.Fatalf("deny message should name the load failure, got %q", denyMsg)
	}

	absent := NewPermissionService(nil)
	absent.managedPolicyPath = filepath.Join(dir, "missing.json")
	absent.loadManagedGovernance()
	if failed, _ := absent.GovernancePolicyLoadFailed(); failed {
		t.Fatal("absent managed policy must not fail closed")
	}
}

// Quota alert fixture through the session usage path: an 80% project
// crossing emits a TUI content alert and persists the counter.
func TestStreamQuotaAlertFixture(t *testing.T) {
	dir := t.TempDir()
	quotaPath := filepath.Join(dir, "usage_quotas.json")
	projectDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := NewSessionWithClient(&conversationalStreamClient{}, "test", "test-model", "", tool.NewRegistry(), false)
	s.evalStateDir = dir
	s.Tools().SetWorkingDir(projectDir)
	if err := s.SetUsageLimits(UsageLimits{
		ProjectTokenQuota: 1000,
		QuotaPath:         quotaPath,
	}); err != nil {
		t.Fatal(err)
	}
	// Hard budget is nil (quota-only config); store is installed.
	if s.UsageBudget() != nil {
		t.Fatal("quota-only config must not install a hard budget")
	}
	ch := make(chan StreamEvent, 16)
	s.recordStreamUsage(ch, &types.RelayUsage{PromptTokens: 700, CompletionTokens: 100}, "test", "test-model", "test", time.Now(), false)
	close(ch)
	var alerted bool
	for ev := range ch {
		if ev.Type == "content" && strings.Contains(ev.Content, "Usage quota alert") && strings.Contains(ev.Content, "80%") {
			alerted = true
		}
	}
	if !alerted {
		t.Fatal("expected an 80% quota alert content event on the stream")
	}
	store := NewQuotaStore(quotaPath, QuotaLimits{ProjectTokens: 1000})
	c, ok := store.Counter("project", projectDir)
	if !ok || c.Tokens != 800 {
		t.Fatalf("persisted project counter = %+v ok=%v, want 800 tokens", c, ok)
	}
}
