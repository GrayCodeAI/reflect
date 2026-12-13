package oteltrace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// Host event kinds emitted by the Reflect host (not the model/provider).
const (
	HostEventTurnStart  = "turn.start"
	HostEventTurnEnd    = "turn.end"
	HostEventToolStart  = "tool.start"
	HostEventToolEnd    = "tool.end"
	HostEventApproval   = "approval"
	HostEventCompaction = "compaction"
	HostEventError      = "error"
)

// HostEvent is a content-free observability fact. It deliberately has NO
// fields for prompts, message content, tool arguments/results, file paths
// from tool input, or error message text: spans must never carry content
// or secrets. Only identifiers, categorical status, durations, and counts
// may travel. ErrorKind is a category derived from the error type
// (see CategorizeError), never the error's message.
//
// There is deliberately no TurnID field: no sound session-persistent turn
// sequence exists in the host (the stream-local turn counter resets on
// every Stream() call, and the journal-derived turn restarts for
// nil-journal and fresh-journal sessions), so stamping one would collide
// across turns of a single session. See
// docs/plans/top20-improve7-batch-c.md.
type HostEvent struct {
	Kind               string    `json:"kind"`
	Timestamp          time.Time `json:"timestamp"`
	SessionID          string    `json:"session_id,omitempty"`
	ToolName           string    `json:"tool_name,omitempty"`
	ToolCallID         string    `json:"tool_call_id,omitempty"`
	ApprovalDecision   string    `json:"approval_decision,omitempty"` // allow | deny
	CompactionStrategy string    `json:"compaction_strategy,omitempty"`
	Status             string    `json:"status,omitempty"` // ok | error | canceled | timeout
	ErrorKind          string    `json:"error_kind,omitempty"`
	DurationMS         int64     `json:"duration_ms,omitempty"`
	PromptTokens       int       `json:"prompt_tokens,omitempty"`
	CompletionTokens   int       `json:"completion_tokens,omitempty"`
	CachedTokens       int       `json:"cached_tokens,omitempty"`
	MessageCount       int       `json:"message_count,omitempty"`
	CostUSD            float64   `json:"cost_usd,omitempty"`
	Model              string    `json:"model,omitempty"`
	Provider           string    `json:"provider,omitempty"`
}

// Emitter receives host events. Implementations must stay content-free:
// they receive only the safe HostEvent shape above.
type Emitter interface {
	Enabled() bool
	Emit(HostEvent)
}

// NoopEmitter drops every event. It is the default.
type NoopEmitter struct{}

func (NoopEmitter) Enabled() bool  { return false }
func (NoopEmitter) Emit(HostEvent) {}
func (NoopEmitter) Close() error   { return nil }

// JSONLEmitter writes one JSON span-like object per line. The shape is a
// minimal OTLP-JSON-style span record (name + attributes + timestamps),
// not OTLP protobuf/wire. It exists so local file/stdout export needs no
// new dependency and no network: go.opentelemetry.io/otel and its SDK are
// already in go.mod (the OTLP network path in otel_sdk.go), and this
// emitter sits behind the same Emitter interface.
type JSONLEmitter struct {
	mu     sync.Mutex
	w      io.Writer
	closer io.Closer
	enc    *json.Encoder
}

// NewJSONLEmitter returns an enabled emitter writing to w.
func NewJSONLEmitter(w io.Writer) *JSONLEmitter {
	return &JSONLEmitter{w: w, enc: json.NewEncoder(w)}
}

// NewJSONLFileEmitter opens path (append, 0600) for JSONL span export.
func NewJSONLFileEmitter(path string) (*JSONLEmitter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- operator-supplied opt-in path
	if err != nil {
		return nil, fmt.Errorf("oteltrace: open span file: %w", err)
	}
	e := NewJSONLEmitter(f)
	e.closer = f
	return e, nil
}

func (e *JSONLEmitter) Enabled() bool { return e != nil && e.w != nil }

func (e *JSONLEmitter) Emit(ev HostEvent) {
	if !e.Enabled() {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	name := "reflect." + ev.Kind
	record := struct {
		Name       string    `json:"name"`
		Kind       string    `json:"kind"`
		Timestamp  time.Time `json:"timestamp"`
		Attributes HostEvent `json:"attributes"`
	}{Name: name, Kind: ev.Kind, Timestamp: ev.Timestamp, Attributes: ev}

	e.mu.Lock()
	defer e.mu.Unlock()
	_ = e.enc.Encode(record)
}

// Close closes the underlying file, if any. Stdout emitters lose nothing.
func (e *JSONLEmitter) Close() error {
	if e != nil && e.closer != nil {
		return e.closer.Close()
	}
	return nil
}

// NewEmitterFromEnv builds the env-gated emitter. Export is OFF by default:
//   - REFLECT_OTEL_FILE=<path>  append JSONL spans to a local file (0600)
//   - REFLECT_OTEL_STDOUT=1     write JSONL spans to stdout
//
// REFLECT_ENABLE_TELEMETRY=1 alone does NOT enable this emitter (it gates
// the network OTLP path in InitTelemetry); there is no network default.
func NewEmitterFromEnv() (Emitter, error) {
	if path := os.Getenv("REFLECT_OTEL_FILE"); path != "" {
		return NewJSONLFileEmitter(path)
	}
	if os.Getenv("REFLECT_OTEL_STDOUT") == "1" {
		return NewJSONLEmitter(os.Stdout), nil
	}
	return NoopEmitter{}, nil
}

var (
	defaultEmitterMu sync.Mutex
	defaultEmitter   Emitter
)

// DefaultEmitter returns the process-wide emitter, lazily built from the
// environment (no-op unless REFLECT_OTEL_FILE / REFLECT_OTEL_STDOUT opt in).
func DefaultEmitter() Emitter {
	defaultEmitterMu.Lock()
	defer defaultEmitterMu.Unlock()
	if defaultEmitter == nil {
		e, err := NewEmitterFromEnv()
		if err != nil {
			e = NoopEmitter{}
		}
		defaultEmitter = e
	}
	return defaultEmitter
}

// SetDefaultEmitter replaces the process-wide emitter (nil => no-op).
// Intended for wiring in main and for tests.
func SetDefaultEmitter(e Emitter) {
	defaultEmitterMu.Lock()
	defer defaultEmitterMu.Unlock()
	if e == nil {
		e = NoopEmitter{}
	}
	defaultEmitter = e
}

// EmitHostEvent sends ev to the default emitter.
func EmitHostEvent(ev HostEvent) {
	DefaultEmitter().Emit(ev)
}

// ToolStartedEvent builds a tool.start event. The args parameter is
// intentionally accepted-and-ignored so call sites can pass the raw tool
// input without any risk of it reaching a span.
func ToolStartedEvent(toolName, toolCallID string, _ map[string]any) HostEvent {
	return HostEvent{Kind: HostEventToolStart, ToolName: toolName, ToolCallID: toolCallID}
}

// ToolEndedEvent builds a tool.end event from categorical status only.
func ToolEndedEvent(toolName, toolCallID string, d time.Duration, status, errorKind string) HostEvent {
	return HostEvent{
		Kind: HostEventToolEnd, ToolName: toolName, ToolCallID: toolCallID,
		DurationMS: d.Milliseconds(), Status: status, ErrorKind: errorKind,
	}
}

// TurnStartedEvent builds a turn.start (agent-loop iteration) event.
func TurnStartedEvent(sessionID, provider, model string, messageCount int) HostEvent {
	return HostEvent{Kind: HostEventTurnStart, SessionID: sessionID, Provider: provider, Model: model, MessageCount: messageCount}
}

// TurnEndedEvent builds a turn.end event with token counts (no content).
// cachedTokens is the provider-reported cache-read count for the turn, and
// costUSD is the turn's accumulated per-request cost delta; zero values are
// omitted on the wire via the fields' omitempty tags.
func TurnEndedEvent(sessionID string, d time.Duration, promptTokens, completionTokens, cachedTokens int, costUSD float64, status string) HostEvent {
	return HostEvent{
		Kind: HostEventTurnEnd, SessionID: sessionID, DurationMS: d.Milliseconds(),
		PromptTokens: promptTokens, CompletionTokens: completionTokens, CachedTokens: cachedTokens, CostUSD: costUSD, Status: status,
	}
}

// ApprovalEvent builds an approval event: decision + tool name only,
// never the arguments that were approved.
func ApprovalEvent(toolName, decision string) HostEvent {
	return HostEvent{Kind: HostEventApproval, ToolName: toolName, ApprovalDecision: decision}
}

// CompactionEvent builds a compaction event: strategy name only.
func CompactionEvent(strategy string) HostEvent {
	return HostEvent{Kind: HostEventCompaction, CompactionStrategy: strategy}
}

// ErrorEvent builds an error event whose only error-derived field is the
// categorical kind (see CategorizeError). err text is never copied.
func ErrorEvent(err error) HostEvent {
	return HostEvent{Kind: HostEventError, Status: "error", ErrorKind: CategorizeError(err)}
}

// CategorizeError maps an error to a coarse, content-free kind.
func CategorizeError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "other"
	}
}
