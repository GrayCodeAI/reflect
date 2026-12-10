package oteltrace

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// allowedSpanAttributes is the content-safety allowlist for SDK span
// export: only these attribute keys may leave the process in file/stdout
// export. Anything else (notably error.message and any caller-supplied
// content attribute) is dropped before writing.
var allowedSpanAttributes = map[string]bool{
	"provider": true, "model": true, "message_count": true,
	"tool.name": true, "tool.id": true, "session.id": true, "session.start_unix_nano": true, "turn.id": true,
	"error": true, "status": true, "error.kind": true,
	"approval.decision": true, "compaction.strategy": true,
	"duration_ms": true, "prompt_tokens": true, "completion_tokens": true,
	"cached_tokens": true, "cost_usd": true,
}

// SafeSpanExporter is an sdktrace.SpanExporter that writes one JSON object
// per span to w, keeping only allowlisted attributes. It uses the OpenTelemetry
// SDK already in go.mod; it exists so file/stdout export needs no network
// exporter dependency (no stdouttrace/OTLP packages) and no new module.
type SafeSpanExporter struct {
	mu  sync.Mutex
	enc *json.Encoder
}

// NewSafeSpanExporter returns an exporter writing JSONL spans to w.
func NewSafeSpanExporter(w io.Writer) *SafeSpanExporter {
	return &SafeSpanExporter{enc: json.NewEncoder(w)}
}

type exportedSpan struct {
	Name       string         `json:"name"`
	TraceID    string         `json:"trace_id"`
	SpanID     string         `json:"span_id"`
	ParentID   string         `json:"parent_id,omitempty"`
	StartTime  time.Time      `json:"start_time"`
	EndTime    time.Time      `json:"end_time"`
	Attributes map[string]any `json:"attributes,omitempty"`
	Status     string         `json:"status,omitempty"`
}

// ExportSpans implements sdktrace.SpanExporter.
func (e *SafeSpanExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, span := range spans {
		out := exportedSpan{
			Name:      span.Name(),
			TraceID:   span.SpanContext().TraceID().String(),
			SpanID:    span.SpanContext().SpanID().String(),
			StartTime: span.StartTime(),
			EndTime:   span.EndTime(),
			Status:    span.Status().Code.String(),
		}
		if p := span.Parent(); p.IsValid() {
			out.ParentID = p.SpanID().String()
		}
		attrs := make(map[string]any)
		for _, kv := range span.Attributes() {
			if allowedSpanAttributes[string(kv.Key)] {
				attrs[string(kv.Key)] = kv.Value.AsInterface()
			}
		}
		out.Attributes = attrs
		if err := e.enc.Encode(out); err != nil {
			return err
		}
	}
	return nil
}

// Shutdown implements sdktrace.SpanExporter.
func (e *SafeSpanExporter) Shutdown(context.Context) error { return nil }

// ForceFlush implements sdktrace.SpanExporter.
func (e *SafeSpanExporter) ForceFlush(context.Context) error { return nil }
