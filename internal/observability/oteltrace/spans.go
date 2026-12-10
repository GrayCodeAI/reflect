package oteltrace

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

// StartAgentLoopSpan creates a span for the agent loop iteration. The
// sessionID (the session's real persist id, "" only before one is
// assigned) tags the span and travels on the turn.start/turn.end host
// events so ended events emitted by EndSpanWithError can be attributed.
func StartAgentLoopSpan(ctx context.Context, t *Tracer, sessionID, provider, model string, messageCount int) (context.Context, *Span) {
	ctx, span := t.StartSpan(ctx, "agent_loop")
	span.SetTag("session.id", sessionID)
	span.SetTag("provider", provider)
	span.SetTag("model", model)
	span.SetTag("message_count", itoa(messageCount))
	EmitHostEvent(TurnStartedEvent(sessionID, provider, model, messageCount))
	return ctx, span
}

// StartToolSpan creates a span for a tool execution. When ctx carries a
// parent span with a session.id tag (the agent-loop span in the stream
// path), the id is copied onto the tool span and the tool.start event so
// tool.start/tool.end/error events are attributable by session_id. Direct
// ExecuteOne calls on a span-less ctx simply stay unattributed.
func StartToolSpan(ctx context.Context, t *Tracer, toolName, toolID string) (context.Context, *Span) {
	sessionID := ""
	if parent, ok := SpanFromContext(ctx); ok && parent != nil {
		sessionID = parent.Tags["session.id"]
	}
	ctx, span := t.StartSpan(ctx, "tool."+toolName)
	span.SetTag("tool.name", toolName)
	span.SetTag("tool.id", toolID)
	if sessionID != "" {
		span.SetTag("session.id", sessionID)
	}
	ev := ToolStartedEvent(toolName, toolID, nil)
	ev.SessionID = sessionID
	EmitHostEvent(ev)
	return ctx, span
}

// StartSessionSpan creates a span for a full session. sessionID is the
// session's real persist id ("" only before one is assigned); the span's
// start time is additionally tagged under its own key so the timestamp
// never masquerades as the id.
func StartSessionSpan(ctx context.Context, t *Tracer, sessionID string) (context.Context, *Span) {
	ctx, span := t.StartSpan(ctx, "session")
	span.SetTag("session.id", sessionID)
	span.SetTag("session.start_unix_nano", fmt.Sprintf("%d", span.StartTime.UnixNano()))
	return ctx, span
}

// EndSpanWithError finishes a span and marks it as errored if err is non-nil.
// The error message is redacted so secrets/PII that leak into an error string
// are not exported in span attributes (H15).
//
// Host-event emission: on error it keeps the legacy generic error event
// (kind only, never message text), and for tool/agent-loop spans it then
// emits the matching ended event (tool.end / turn.end) with duration and
// categorical status. Other spans (session, ad-hoc) emit no ended event,
// preserving prior behaviour. A disabled (Noop) emitter skips the ended
// branch wholesale — span finishing is unchanged.
func EndSpanWithError(span *Span, err error) {
	if span == nil {
		return
	}
	if err != nil {
		span.SetTag("error", "true")
		span.SetTag("error.message", redactErrorMessage(err))
		// Host-event emission is stricter than the in-memory span tag: only
		// the categorical error kind travels, never the message text.
		ev := ErrorEvent(err)
		ev.ToolName = strings.TrimPrefix(span.Name, "tool.")
		ev.SessionID = span.Tags["session.id"]
		EmitHostEvent(ev)
	}
	span.Finish()
	emitEndedSpanEvent(span, err)
}

// emitEndedSpanEvent emits tool.end for tool.* spans and turn.end for
// agent_loop spans; all other span names are silent. Only categorical
// fields travel: identifiers from span tags, duration, status, and the
// coarse error kind — never args, content, or error text.
func emitEndedSpanEvent(span *Span, err error) {
	if !DefaultEmitter().Enabled() {
		return
	}
	status, errorKind := spanHostStatus(span, err)
	switch {
	case strings.HasPrefix(span.Name, "tool."):
		toolName := span.Tags["tool.name"]
		if toolName == "" {
			toolName = strings.TrimPrefix(span.Name, "tool.")
		}
		endEv := ToolEndedEvent(toolName, span.Tags["tool.id"], span.Duration(), status, errorKind)
		endEv.SessionID = span.Tags["session.id"]
		EmitHostEvent(endEv)
	case span.Name == "agent_loop":
		EmitHostEvent(TurnEndedEvent(span.Tags["session.id"], span.Duration(),
			atoiTag(span, "prompt_tokens"), atoiTag(span, "completion_tokens"), atoiTag(span, "cached_tokens"), atofTag(span, "cost_usd"), status))
	}
}

// spanHostStatus derives the categorical host-event status/error-kind:
// the error wins (canceled/timeout keep their kind as the status, any
// other error is status "error"), then an explicit error=true span tag
// (results flipped to failure by post-processing carry no err), else ok.
func spanHostStatus(span *Span, err error) (status, errorKind string) {
	if err != nil {
		errorKind = CategorizeError(err)
		switch errorKind {
		case "canceled", "timeout":
			return errorKind, errorKind
		default:
			return "error", errorKind
		}
	}
	if span.Tags["error"] == "true" {
		return "error", span.Tags["error.kind"]
	}
	return "ok", ""
}

// atoiTag parses an integer span tag, returning 0 when absent/invalid.
func atoiTag(span *Span, key string) int {
	n, err := strconv.Atoi(span.Tags[key])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// atofTag parses a float span tag, returning 0 when absent/invalid,
// negative, NaN, or infinite.
func atofTag(span *Span, key string) float64 {
	n, err := strconv.ParseFloat(span.Tags[key], 64)
	if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	return n
}

var (
	redactorOnce sync.Once
	redactor     *safety.OutputRedactor
)

// redactErrorMessage applies the shared secret-redaction patterns to an
// error message before it is stored in a span tag.
func redactErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	redactorOnce.Do(func() {
		redactor = safety.NewOutputRedactor()
	})
	if redactor != nil {
		msg = redactor.Redact(msg)
	}
	return msg
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	result := ""
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		result = string(rune('0'+n%10)) + result
		n /= 10
	}
	if neg {
		result = "-" + result
	}
	return result
}
