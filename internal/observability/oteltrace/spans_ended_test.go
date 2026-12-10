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
// tags, and a categorical status on the error path.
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
	if okEnd.Status != "ok" || okEnd.PromptTokens != 123 || okEnd.CompletionTokens != 45 {
		t.Fatalf("ok turn.end = %+v, want ok with 123/45 tokens", okEnd)
	}
	if okEnd.DurationMS < 10 {
		t.Fatalf("ok turn.end duration_ms = %d, want >= 10 (backdated 15ms)", okEnd.DurationMS)
	}
	timeoutEnd := events[4]
	if timeoutEnd.Status != "timeout" {
		t.Fatalf("timeout turn.end status = %q, want timeout (%+v)", timeoutEnd.Status, timeoutEnd)
	}
	if events[0].Provider != "anthropic" || events[0].Model != "model-x" || events[0].MessageCount != 3 {
		t.Fatalf("turn.start = %+v, want provider/model/message-count preserved", events[0])
	}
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
