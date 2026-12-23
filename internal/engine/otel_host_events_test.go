package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/cost"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/observability/oteltrace"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// captureHostEmitter records host events in-process (Enabled=true) so
// engine emission sites can be asserted on the safe HostEvent shape.
type captureHostEmitter struct {
	mu     sync.Mutex
	events []oteltrace.HostEvent
}

func (c *captureHostEmitter) Enabled() bool { return true }
func (c *captureHostEmitter) Emit(ev oteltrace.HostEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}
func (c *captureHostEmitter) Close() error { return nil }

func (c *captureHostEmitter) find(kind string) []oteltrace.HostEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []oteltrace.HostEvent
	for _, ev := range c.events {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

func (c *captureHostEmitter) all() []oteltrace.HostEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]oteltrace.HostEvent(nil), c.events...)
}

func installCaptureHostEmitter(t *testing.T) *captureHostEmitter {
	t.Helper()
	cap := &captureHostEmitter{}
	prev := oteltrace.DefaultEmitter()
	oteltrace.SetDefaultEmitter(cap)
	t.Cleanup(func() { oteltrace.SetDefaultEmitter(prev) })
	return cap
}

const otelTestSecret = "sk-otel-secret-must-not-leak"

// TestOtelApprovalAndToolEndedEventsAllow: a permitted+executed tool
// emits approval(allow) and tool.end(ok) carrying no args/content.
func TestOtelApprovalAndToolEndedEventsAllow(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	sess := NewSession("test", "test", "system", tool.NewRegistry(orderedReadTool{}))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	cap := installCaptureHostEmitter(t)

	ch := make(chan StreamEvent, 16)
	call := types.ToolCall{
		ID:        "ok-1",
		Name:      "Read",
		Arguments: map[string]interface{}{"id": 7, "delay": 3, "note": otelTestSecret},
	}
	results := sess.Tools().ExecuteAll(context.Background(), []types.ToolCall{call}, ch, 0, "")
	if len(results) != 1 || results[0].isErr {
		t.Fatalf("allow call must succeed: %+v", results)
	}

	approvals := cap.find(oteltrace.HostEventApproval)
	if len(approvals) != 1 || approvals[0].ToolName != "Read" || approvals[0].ApprovalDecision != "allow" {
		t.Fatalf("approval events = %+v, want exactly one Read/allow", approvals)
	}
	ends := cap.find(oteltrace.HostEventToolEnd)
	if len(ends) != 1 || ends[0].ToolName != "Read" || ends[0].ToolCallID != "ok-1" || ends[0].Status != "ok" || ends[0].ErrorKind != "" {
		t.Fatalf("tool.end events = %+v, want one Read/ok-1/ok", ends)
	}
	if len(cap.find(oteltrace.HostEventToolStart)) != 1 {
		t.Fatalf("tool.start events = %+v, want exactly one", cap.find(oteltrace.HostEventToolStart))
	}
	blob := fmt.Sprintf("%+v", cap.all())
	if strings.Contains(blob, otelTestSecret) || strings.Contains(blob, "result-7") {
		t.Fatalf("host events leaked args/content: %s", blob)
	}
}

// TestOtelApprovalAndToolEndedEventsDeny: a denied tool emits
// approval(deny) and tool.end(error/other) via the finishDenied path,
// with no denial text or args in any host event.
func TestOtelApprovalAndToolEndedEventsDeny(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	sess := NewSession("test", "test", "system", tool.NewRegistry(orderedReadTool{}))
	sess.PermSvc().SetDryRun(true)
	cap := installCaptureHostEmitter(t)

	ch := make(chan StreamEvent, 8)
	call := types.ToolCall{
		ID:        "denied-1",
		Name:      "Read",
		Arguments: map[string]interface{}{"id": 7, "note": otelTestSecret},
	}
	results := sess.Tools().ExecuteAll(context.Background(), []types.ToolCall{call}, ch, 0, "")
	if len(results) != 1 || !results[0].isErr {
		t.Fatalf("denied call must fail: %+v", results)
	}

	approvals := cap.find(oteltrace.HostEventApproval)
	if len(approvals) != 1 || approvals[0].ToolName != "Read" || approvals[0].ApprovalDecision != "deny" {
		t.Fatalf("approval events = %+v, want exactly one Read/deny", approvals)
	}
	ends := cap.find(oteltrace.HostEventToolEnd)
	if len(ends) != 1 || ends[0].ToolName != "Read" || ends[0].ToolCallID != "denied-1" || ends[0].Status != "error" || ends[0].ErrorKind != "other" {
		t.Fatalf("tool.end events = %+v, want one Read/denied-1/error/other", ends)
	}
	blob := fmt.Sprintf("%+v", cap.all())
	if strings.Contains(blob, otelTestSecret) || strings.Contains(blob, results[0].output) {
		t.Fatalf("host events leaked args/denial text: %s (output %q)", blob, results[0].output)
	}
}

// TestOtelCompactionEventEmitted: recordCompaction emits
// compaction(strategy) only — never the summary text — and an empty
// strategy emits nothing.
func TestOtelCompactionEventEmitted(t *testing.T) {
	cap := installCaptureHostEmitter(t)
	s := testSession(t, 128000)
	s.lastCompactionSummary = "summary containing " + otelTestSecret
	s.lastCompactionMsgDelta = 2
	s.recordCompaction("smart", 1000, 100, false)
	s.recordCompaction("", 1000, 100, false)

	events := cap.find(oteltrace.HostEventCompaction)
	if len(events) != 1 || events[0].CompactionStrategy != "smart" {
		t.Fatalf("compaction events = %+v, want exactly one strategy=smart", events)
	}
	blob := fmt.Sprintf("%+v", cap.all())
	if strings.Contains(blob, otelTestSecret) || strings.Contains(blob, "summary containing") {
		t.Fatalf("compaction host event leaked summary text: %s", blob)
	}
}

// TestOtelTurnEventsCarrySessionIDAndTokens: a full streamed turn emits
// turn.start/turn.end with the session's real persist id, and turn.end
// carries the usage token counts from the stream (including cached tokens
// from CacheReadTokens). The session span is tagged with the same real id.
func TestOtelTurnEventsCarrySessionIDAndTokens(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	client := &resilienceBoundaryClient{streams: [][]types.RelayStreamEvent{
		{
			{Type: "content", Content: "Hello."},
			{Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: 11, CompletionTokens: 7, CacheReadTokens: 9}},
		},
	}}
	sess := NewSessionWithClient(client, "test", "test-model", "test system", tool.NewRegistry(orderedReadTool{}), false)
	sess.SetPersistID("sess-turn-1")
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	sess.LifecycleSvc().Limits().SetMaxTurns(3)
	cap := installCaptureHostEmitter(t)

	sess.AddUser("Say hello.")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := sess.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range stream {
	}

	starts := cap.find(oteltrace.HostEventTurnStart)
	if len(starts) != 1 || starts[0].SessionID != "sess-turn-1" {
		t.Fatalf("turn.start events = %+v, want exactly one with session sess-turn-1", starts)
	}
	ends := cap.find(oteltrace.HostEventTurnEnd)
	if len(ends) != 1 || ends[0].SessionID != "sess-turn-1" || ends[0].Status != "ok" ||
		ends[0].PromptTokens != 11 || ends[0].CompletionTokens != 7 || ends[0].CachedTokens != 9 {
		t.Fatalf("turn.end events = %+v, want one sess-turn-1/ok with 11/7 tokens and 9 cached tokens", ends)
	}

	// The session span must carry the real session id (not a timestamp).
	if sess.SessionID() != "sess-turn-1" {
		t.Fatalf("sess.SessionID() = %q, want sess-turn-1", sess.SessionID())
	}
	if tr := sess.TracerValue(); tr == nil {
		t.Fatal("session tracer is nil")
	} else {
		var sessionSpan *oteltrace.Span
		for _, sp := range tr.Spans() {
			if sp.Name == "session" {
				sessionSpan = sp
				break
			}
		}
		if sessionSpan == nil {
			t.Fatal("no session span recorded by tracer")
		}
		if got := sessionSpan.Tags["session.id"]; got != sess.SessionID() {
			t.Fatalf("session span session.id tag = %q, want SessionID() %q", got, sess.SessionID())
		}
		if raw := sessionSpan.Tags["session.start_unix_nano"]; raw == "" {
			t.Fatal("session span missing session.start_unix_nano tag")
		}
	}
}

// TestOtelTurnEndedCarriesCostUSD: turn.end carries the turn's
// accumulated per-request cost delta (streaming usage + done usage),
// equal to the session cost tracker's delta for the turn. The wire
// shape carries no turn_id (the field was deleted: no sound
// session-persistent turn sequence exists).
func TestOtelTurnEndedCarriesCostUSD(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	const model = "openai/otel-cost-model"
	cost.RegisterLivePricing(model, 2, 4)
	client := &resilienceBoundaryClient{streams: [][]types.RelayStreamEvent{
		{
			{Type: "content", Content: "Hello."},
			// First usage event: 1M prompt tokens → $2.
			{Type: "usage", Usage: &types.RelayUsage{PromptTokens: 1_000_000, CompletionTokens: 0}},
			// Distinct done usage: 500k prompt ($1) + 250k completion ($1) → $2.
			{Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: 500_000, CompletionTokens: 250_000}},
		},
	}}
	sess := NewSessionWithClient(client, "test", model, "test system", tool.NewRegistry(orderedReadTool{}), false)
	sess.SetPersistID("sess-cost-1")
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	sess.LifecycleSvc().Limits().SetMaxTurns(3)
	cap := installCaptureHostEmitter(t)

	sess.AddUser("Say hello.")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := sess.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range stream {
	}

	ends := cap.find(oteltrace.HostEventTurnEnd)
	if len(ends) != 1 {
		t.Fatalf("turn.end events = %+v, want exactly one", ends)
	}
	if ends[0].CostUSD != 4 {
		t.Fatalf("turn.end cost_usd = %v, want 4 (2 from usage event + 2 from done usage)", ends[0].CostUSD)
	}
	if ends[0].CostUSD != sess.CostValue().Total() {
		t.Fatalf("turn.end cost_usd = %v, session cost total = %v, want equal deltas",
			ends[0].CostUSD, sess.CostValue().Total())
	}
	if ends[0].PromptTokens != 1_500_000 || ends[0].CompletionTokens != 250_000 {
		t.Fatalf("turn.end tokens = %d/%d, want 1500000/250000, of the same requests as the cost",
			ends[0].PromptTokens, ends[0].CompletionTokens)
	}
	blob := fmt.Sprintf("%+v", cap.all())
	if strings.Contains(blob, "turn_id") {
		t.Fatalf("host events still carry a turn_id after field deletion: %s", blob)
	}
}

// TestOtelStreamedToolEventsCarrySessionID: in the production Stream path
// the agent-loop span is the ctx parent of tool execution, so tool.start
// and tool.end carry the session's real persist id. A direct ExecuteAll on
// a background ctx (no parent span) stays unattributed.
func TestOtelStreamedToolEventsCarrySessionID(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	client := &resilienceBoundaryClient{streams: [][]types.RelayStreamEvent{
		{{Type: "tool_call", ToolCall: &types.ToolCall{ID: "read-9", Name: "Read", Arguments: map[string]interface{}{"id": 9}}}, {Type: "done", StopReason: "tool_use", Usage: &types.RelayUsage{PromptTokens: 20, CompletionTokens: 3}}},
		{{Type: "content", Content: "Read complete."}, {Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: 30, CompletionTokens: 4}}},
	}}
	sess := NewSessionWithClient(client, "test", "test-model", "test system", tool.NewRegistry(orderedReadTool{}), false)
	sess.SetPersistID("sess-tool-stream-1")
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	sess.LifecycleSvc().Limits().SetMaxTurns(3)
	cap := installCaptureHostEmitter(t)

	sess.AddUser("Inspect the file.")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := sess.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range stream {
	}

	starts := cap.find(oteltrace.HostEventToolStart)
	if len(starts) != 1 || starts[0].SessionID != "sess-tool-stream-1" || starts[0].ToolCallID != "read-9" {
		t.Fatalf("tool.start events = %+v, want one read-9 with session sess-tool-stream-1", starts)
	}
	ends := cap.find(oteltrace.HostEventToolEnd)
	if len(ends) != 1 || ends[0].SessionID != "sess-tool-stream-1" || ends[0].ToolCallID != "read-9" || ends[0].Status != "ok" {
		t.Fatalf("tool.end events = %+v, want one read-9/ok with session sess-tool-stream-1", ends)
	}
	if errs := cap.find(oteltrace.HostEventError); len(errs) != 0 {
		t.Fatalf("unexpected error events = %+v", errs)
	}

	// Direct ExecuteAll on a span-less ctx: no parent to copy from, so the
	// tool events stay unattributed even though the session has an id.
	cap.mu.Lock()
	cap.events = nil
	cap.mu.Unlock()
	results := sess.Tools().ExecuteAll(context.Background(), []types.ToolCall{{ID: "direct-1", Name: "Read", Arguments: map[string]interface{}{"id": 9}}}, make(chan StreamEvent, 8), 0, "")
	if len(results) != 1 || results[0].isErr {
		t.Fatalf("direct call must succeed: %+v", results)
	}
	for _, kind := range []string{oteltrace.HostEventToolStart, oteltrace.HostEventToolEnd} {
		for _, ev := range cap.find(kind) {
			if ev.SessionID != "" {
				t.Fatalf("direct %s event session_id = %q, want unattributed", kind, ev.SessionID)
			}
		}
	}
}

// TestOtelDisabledEmitterLeavesToolResultsUnchanged: with the Noop
// default emitter, execution results are identical (allow succeeds,
// deny fails) — emission is fully inert when disabled.
func TestOtelDisabledEmitterLeavesToolResultsUnchanged(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	prev := oteltrace.DefaultEmitter()
	oteltrace.SetDefaultEmitter(oteltrace.NoopEmitter{})
	defer oteltrace.SetDefaultEmitter(prev)

	sess := NewSession("test", "test", "system", tool.NewRegistry(orderedReadTool{}))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	results := sess.Tools().ExecuteAll(context.Background(),
		[]types.ToolCall{{ID: "ok-1", Name: "Read", Arguments: map[string]interface{}{"id": 7}}},
		make(chan StreamEvent, 8), 0, "")
	if len(results) != 1 || results[0].isErr || results[0].output != "result-7" {
		t.Fatalf("disabled emitter changed allow result: %+v", results)
	}

	sess.PermSvc().SetDryRun(true)
	results = sess.Tools().ExecuteAll(context.Background(),
		[]types.ToolCall{{ID: "denied-1", Name: "Read", Arguments: map[string]interface{}{"id": 7}}},
		make(chan StreamEvent, 8), 0, "")
	if len(results) != 1 || !results[0].isErr {
		t.Fatalf("disabled emitter changed deny result: %+v", results)
	}
}
