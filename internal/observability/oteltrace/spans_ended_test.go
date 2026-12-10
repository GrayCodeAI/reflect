package oteltrace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// parseHostEventRecords decodes the JSONL emitter's records back into
// HostEvents (attributes), in emission order.
func parseHostEventRecords(t *testing.T, buf *bytes.Buffer) []HostEvent {
	t.Helper()
	var out []HostEvent
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec struct {
			Attributes HostEvent `json:"attributes"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode host-event record %q: %v", line, err)
		}
		out = append(out, rec.Attributes)
	}
	return out
}

func kindsOf(events []HostEvent) []string {
	kinds := make([]string, len(events))
	for i, ev := range events {
		kinds[i] = ev.Kind
	}
	return kinds
}

// TestOtelToolEndedEventEmitted: EndSpanWithError emits tool.end (ok and
// error paths) with duration/status and only categorical error info.
func TestOtelToolEndedEventEmitted(t *testing.T) {
	var buf bytes.Buffer
	prev := DefaultEmitter()
	SetDefaultEmitter(NewJSONLEmitter(&buf))
	defer SetDefaultEmitter(prev)

	tr := NewTracer()
	_, span := StartToolSpan(context.Background(), tr, "Bash", "call-1")
	span.StartTime = time.Now().Add(-12 * time.Millisecond)
	EndSpanWithError(span, nil)

	_, span2 := StartToolSpan(context.Background(), tr, "Bash", "call-2")
	span2.StartTime = time.Now().Add(-12 * time.Millisecond)
	EndSpanWithError(span2, errors.New("dial failed with "+testSecret))

	events := parseHostEventRecords(t, &buf)
	wantKinds := []string{HostEventToolStart, HostEventToolEnd, HostEventToolStart, HostEventError, HostEventToolEnd}
	if len(events) != len(wantKinds) {
		t.Fatalf("events = %v, want kinds %v\n%s", kindsOf(events), wantKinds, buf.String())
	}
	for i, want := range wantKinds {
		if events[i].Kind != want {
			t.Fatalf("event[%d].kind = %q, want %q (all: %v)", i, events[i].Kind, want, kindsOf(events))
		}
	}
	okEnd := events[1]
	if okEnd.ToolName != "Bash" || okEnd.ToolCallID != "call-1" || okEnd.Status != "ok" || okEnd.ErrorKind != "" {
		t.Fatalf("ok tool.end = %+v, want Bash/call-1/ok/no error kind", okEnd)
	}
	if okEnd.DurationMS < 10 {
		t.Fatalf("ok tool.end duration_ms = %d, want >= 10 (backdated 12ms)", okEnd.DurationMS)
	}
	errEnd := events[4]
	if errEnd.ToolName != "Bash" || errEnd.ToolCallID != "call-2" || errEnd.Status != "error" || errEnd.ErrorKind != "other" {
		t.Fatalf("error tool.end = %+v, want Bash/call-2/error/other", errEnd)
	}
	if events[3].ErrorKind != "other" {
		t.Fatalf("legacy error event kind = %+v, want error_kind=other preserved", events[3])
	}
	out := buf.String()
	if strings.Contains(out, testSecret) || strings.Contains(out, "dial failed") {
		t.Fatalf("error text leaked into host events:\n%s", out)
	}
}

// TestOtelTurnEndedEventCarriesSessionID: agent_loop spans emit turn.end
// with the real session id (threaded through StartAgentLoopSpan), token
// tags (including cached_tokens), and a categorical status on the error path.
func TestOtelTurnEndedEventCarriesSessionID(t *testing.T) {
	var buf bytes.Buffer
	prev := DefaultEmitter()
	SetDefaultEmitter(NewJSONLEmitter(&buf))
	defer SetDefaultEmitter(prev)

	tr := NewTracer()
	_, span := StartAgentLoopSpan(context.Background(), tr, "sess-42", "anthropic", "model-x", 3)
	span.StartTime = time.Now().Add(-15 * time.Millisecond)
	span.SetTag("prompt_tokens", "123")
	span.SetTag("completion_tokens", "45")
	span.SetTag("cached_tokens", "17")
	span.SetTag("cost_usd", "0.0123")
	EndSpanWithError(span, nil)

	_, span2 := StartAgentLoopSpan(context.Background(), tr, "sess-42", "anthropic", "model-x", 4)
	span2.StartTime = time.Now().Add(-15 * time.Millisecond)
	EndSpanWithError(span2, context.DeadlineExceeded)

	events := parseHostEventRecords(t, &buf)
	wantKinds := []string{HostEventTurnStart, HostEventTurnEnd, HostEventTurnStart, HostEventError, HostEventTurnEnd}
	if len(events) != len(wantKinds) {
		t.Fatalf("events = %v, want kinds %v\n%s", kindsOf(events), wantKinds, buf.String())
	}
	for i, want := range wantKinds {
		if events[i].Kind != want {
			t.Fatalf("event[%d].kind = %q, want %q (all: %v)", i, events[i].Kind, want, kindsOf(events))
		}
		if events[i].SessionID != "sess-42" {
			t.Fatalf("event[%d] (%s) session_id = %q, want sess-42", i, events[i].Kind, events[i].SessionID)
		}
	}
	okEnd := events[1]
	if okEnd.Status != "ok" || okEnd.PromptTokens != 123 || okEnd.CompletionTokens != 45 || okEnd.CachedTokens != 17 {
		t.Fatalf("ok turn.end = %+v, want ok with 123/45 tokens and 17 cached tokens", okEnd)
	}
	if okEnd.CostUSD != 0.0123 {
		t.Fatalf("ok turn.end cost_usd = %v, want 0.0123 from the cost_usd span tag", okEnd.CostUSD)
	}
	if okEnd.DurationMS < 10 {
		t.Fatalf("ok turn.end duration_ms = %d, want >= 10 (backdated 15ms)", okEnd.DurationMS)
	}
	timeoutEnd := events[4]
	if timeoutEnd.Status != "timeout" {
		t.Fatalf("timeout turn.end status = %q, want timeout (%+v)", timeoutEnd.Status, timeoutEnd)
	}
	if timeoutEnd.CachedTokens != 0 {
		t.Fatalf("timeout turn.end cached_tokens = %d, want 0 when no cached tag was set (%+v)", timeoutEnd.CachedTokens, timeoutEnd)
	}
	if timeoutEnd.CostUSD != 0 {
		t.Fatalf("timeout turn.end cost_usd = %v, want 0 when no cost tag was set (%+v)", timeoutEnd.CostUSD, timeoutEnd)
	}
	// The deleted TurnID field must not reappear on the wire.
	if strings.Contains(buf.String(), "turn_id") {
		t.Fatalf("host-event JSON still carries turn_id after field deletion:\n%s", buf.String())
	}
	if strings.Contains(buf.String(), `"cost_usd":0}`) || strings.Contains(buf.String(), `"cost_usd":0,`) {
		t.Fatalf("zero cost_usd leaked onto the wire instead of being omitted:\n%s", buf.String())
	}
	if events[0].Provider != "anthropic" || events[0].Model != "model-x" || events[0].MessageCount != 3 {
		t.Fatalf("turn.start = %+v, want provider/model/message-count preserved", events[0])
	}
}

// TestOtelAtofTagRejectsInvalid: cost_usd tag parsing is fail-closed —
// absent, unparsable, negative, NaN, and infinite values all read as 0
// (and stay off the wire via omitempty).
func TestOtelAtofTagRejectsInvalid(t *testing.T) {
	tr := NewTracer()
	_, span := tr.StartSpan(context.Background(), "agent_loop")
	cases := map[string]float64{
		"":     0,
		"abc":  0,
		"-1":   0,
		"NaN":  0,
		"+Inf": 0,
		"0":    0,
		"0.5":  0.5,
		"2":    2,
	}
	for raw, want := range cases {
		span.SetTag("cost_usd", raw)
		if got := atofTag(span, "cost_usd"); got != want {
			t.Fatalf("atofTag(cost_usd=%q) = %v, want %v", raw, got, want)
		}
	}
	span.Finish()
}

// TestOtelEndedEventsDisabledEmitterNoop: with the default Noop emitter,
// spans still finish normally and nothing changes; a nil span is safe.
func TestOtelEndedEventsDisabledEmitterNoop(t *testing.T) {
	prev := DefaultEmitter()
	SetDefaultEmitter(NoopEmitter{})
	defer SetDefaultEmitter(prev)

	tr := NewTracer()
	_, span := StartToolSpan(context.Background(), tr, "Bash", "call-1")
	EndSpanWithError(span, errors.New("boom "+testSecret))
	if span.EndTime.IsZero() {
		t.Fatal("span must still finish with a disabled emitter")
	}
	if span.Tags["error"] != "true" {
		t.Fatal("error tag must still be set with a disabled emitter")
	}
	_, loop := StartAgentLoopSpan(context.Background(), tr, "sess-1", "p", "m", 1)
	EndSpanWithError(loop, nil)
	if loop.EndTime.IsZero() {
		t.Fatal("agent-loop span must still finish with a disabled emitter")
	}
	EndSpanWithError(nil, errors.New("no span")) // must not panic
}

// TestOtelStartSessionSpanTagsRealSessionID: the session span's session.id
// tag is the real session id passed in, and the start timestamp travels
// under its own session.start_unix_nano key instead of masquerading as the id.
func TestOtelStartSessionSpanTagsRealSessionID(t *testing.T) {
	tr := NewTracer()
	_, span := StartSessionSpan(context.Background(), tr, "sess-real-9")
	if got := span.Tags["session.id"]; got != "sess-real-9" {
		t.Fatalf("session.id tag = %q, want %q", got, "sess-real-9")
	}
	raw := span.Tags["session.start_unix_nano"]
	if raw == "" || raw == "sess-real-9" {
		t.Fatalf("session.start_unix_nano tag = %q, want a numeric timestamp separate from the id", raw)
	}
	// strconv-free numeric check: every byte must be a digit (UnixNano).
	for _, r := range raw {
		if r < '0' || r > '9' {
			t.Fatalf("session.start_unix_nano tag = %q, want digits only", raw)
		}
	}
	if len(raw) < 10 {
		t.Fatalf("session.start_unix_nano tag = %q, want a UnixNano-scale value", raw)
	}
}

// TestOtelToolEventsCarryParentSessionID: a tool span started in the
// agent-loop span's ctx copies its session.id tag, and tool.start,
// tool.end (ok and error), and the legacy error event all carry
// session_id so the JSONL stream is attributable by session.
func TestOtelToolEventsCarryParentSessionID(t *testing.T) {
	var buf bytes.Buffer
	prev := DefaultEmitter()
	SetDefaultEmitter(NewJSONLEmitter(&buf))
	defer SetDefaultEmitter(prev)

	tr := NewTracer()
	loopCtx, _ := StartAgentLoopSpan(context.Background(), tr, "sess-tool-1", "p", "m", 1)

	_, toolSpan := StartToolSpan(loopCtx, tr, "Bash", "call-9")
	if got := toolSpan.Tags["session.id"]; got != "sess-tool-1" {
		t.Fatalf("tool span session.id tag = %q, want sess-tool-1 (copied from parent)", got)
	}
	EndSpanWithError(toolSpan, nil)

	_, toolSpan2 := StartToolSpan(loopCtx, tr, "Bash", "call-10")
	EndSpanWithError(toolSpan2, errors.New("boom "+testSecret))

	events := parseHostEventRecords(t, &buf)
	wantKinds := []string{HostEventTurnStart, HostEventToolStart, HostEventToolEnd, HostEventToolStart, HostEventError, HostEventToolEnd}
	if len(events) != len(wantKinds) {
		t.Fatalf("events = %v, want kinds %v\n%s", kindsOf(events), wantKinds, buf.String())
	}
	for i, want := range wantKinds {
		if events[i].Kind != want {
			t.Fatalf("event[%d].kind = %q, want %q (all: %v)", i, events[i].Kind, want, kindsOf(events))
		}
		if events[i].SessionID != "sess-tool-1" {
			t.Fatalf("event[%d] (%s) session_id = %q, want sess-tool-1", i, events[i].Kind, events[i].SessionID)
		}
	}
	if strings.Contains(buf.String(), testSecret) {
		t.Fatalf("error text leaked into host events:\n%s", buf.String())
	}
}

// TestOtelToolEventsWithoutParentUnattributed: a tool span on a span-less
// ctx (direct ExecuteOne callers) keeps the prior behaviour — no
// session.id tag and no session_id key on the wire.
func TestOtelToolEventsWithoutParentUnattributed(t *testing.T) {
	var buf bytes.Buffer
	prev := DefaultEmitter()
	SetDefaultEmitter(NewJSONLEmitter(&buf))
	defer SetDefaultEmitter(prev)

	tr := NewTracer()
	_, span := StartToolSpan(context.Background(), tr, "Bash", "call-1")
	if got := span.Tags["session.id"]; got != "" {
		t.Fatalf("tool span session.id tag = %q, want absent without a parent span", got)
	}
	EndSpanWithError(span, errors.New("boom "+testSecret))

	events := parseHostEventRecords(t, &buf)
	for _, ev := range events {
		if ev.SessionID != "" {
			t.Fatalf("event (%s) session_id = %q, want unattributed", ev.Kind, ev.SessionID)
		}
	}
	if strings.Contains(buf.String(), "session_id") {
		t.Fatalf("unattributed events must not carry a session_id key:\n%s", buf.String())
	}
}

// TestOtelNonToolSpanEmitsNoEndedEvent: session/ad-hoc spans keep the
// legacy silence (no tool.end/turn.end, no error event on success).
func TestOtelNonToolSpanEmitsNoEndedEvent(t *testing.T) {
	var buf bytes.Buffer
	prev := DefaultEmitter()
	SetDefaultEmitter(NewJSONLEmitter(&buf))
	defer SetDefaultEmitter(prev)

	tr := NewTracer()
	_, span := StartSessionSpan(context.Background(), tr, "sess-9")
	EndSpanWithError(span, nil)
	_, plain := tr.StartSpan(context.Background(), "test")
	EndSpanWithError(plain, nil)
	if buf.Len() != 0 {
		t.Fatalf("non-tool spans must emit nothing, got:\n%s", buf.String())
	}
}
