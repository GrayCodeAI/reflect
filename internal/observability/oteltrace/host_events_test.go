package oteltrace

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const testSecret = "sk-ant-api03-TESTSECRETVALUE-do-not-export"

// TestHostEmitterOffByDefault: with no REFLECT_OTEL_FILE/STDOUT opt-in the
// emitter is a no-op, even when the network-telemetry flag is set.
func TestHostEmitterOffByDefault(t *testing.T) {
	t.Setenv("REFLECT_OTEL_FILE", "")
	t.Setenv("REFLECT_OTEL_STDOUT", "")
	e, err := NewEmitterFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if e.Enabled() {
		t.Fatal("emitter must be off by default")
	}
	t.Setenv("REFLECT_ENABLE_TELEMETRY", "1")
	e, _ = NewEmitterFromEnv()
	if e.Enabled() {
		t.Fatal("REFLECT_ENABLE_TELEMETRY alone must not enable file/stdout export (no network default)")
	}
}

// TestHostEventContentSafety: a secret carried in tool arguments (or in an
// error message) never appears in emitted span output.
func TestHostEventContentSafety(t *testing.T) {
	var buf bytes.Buffer
	em := NewJSONLEmitter(&buf)

	// Tool args are accepted by the helper and intentionally dropped.
	em.Emit(ToolStartedEvent("Bash", "call-1", map[string]any{"command": "curl -H " + testSecret}))
	em.Emit(ToolEndedEvent("Bash", "call-1", 12*time.Millisecond, "error", CategorizeError(errors.New("failed with key "+testSecret))))
	em.Emit(ErrorEvent(errors.New("auth failed: " + testSecret)))
	em.Emit(ApprovalEvent("Bash", "allow"))
	em.Emit(TurnStartedEvent("sess-1", "test", "model-x", 3))
	em.Emit(CompactionEvent("micro"))

	out := buf.String()
	if strings.Contains(out, testSecret) || strings.Contains(out, "sk-ant") {
		t.Fatalf("secret leaked into span output:\n%s", out)
	}
	if !strings.Contains(out, `"tool_name":"Bash"`) || !strings.Contains(out, `"error_kind":"other"`) {
		t.Fatalf("expected safe categorical attributes in output:\n%s", out)
	}
	// Only allowlisted-ish fields exist on HostEvent by construction.
	if strings.Contains(out, "command") {
		t.Fatalf("tool argument content leaked:\n%s", out)
	}
}

// TestSafeSpanExporterAllowlist: SDK spans carrying a secret attribute or
// error.message are exported with those attributes dropped.
func TestSafeSpanExporterAllowlist(t *testing.T) {
	var buf bytes.Buffer
	exporter := NewSafeSpanExporter(&buf)
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	_, span := tp.Tracer("test").Start(context.Background(), "tool.Bash")
	span.SetAttributes(
		attribute.String("tool.name", "Bash"),
		attribute.String("api_key", testSecret),
		attribute.String("error.message", "boom "+testSecret),
		attribute.String("session.id", "sess-9"),
	)
	span.End()
	_ = tp.ForceFlush(context.Background())

	out := buf.String()
	if strings.Contains(out, testSecret) || strings.Contains(out, "api_key") || strings.Contains(out, "error.message") {
		t.Fatalf("non-allowlisted attribute leaked:\n%s", out)
	}
	if !strings.Contains(out, "tool.Bash") || !strings.Contains(out, "sess-9") {
		t.Fatalf("allowlisted attributes missing:\n%s", out)
	}
}

func TestEndSpanWithErrorEmitsKindOnly(t *testing.T) {
	var buf bytes.Buffer
	prev := DefaultEmitter()
	SetDefaultEmitter(NewJSONLEmitter(&buf))
	defer SetDefaultEmitter(prev)

	tr := NewTracer()
	_, span := tr.StartSpan(context.Background(), "tool.Bash")
	EndSpanWithError(span, errors.New("dial failed with "+testSecret))

	out := buf.String()
	if strings.Contains(out, testSecret) || strings.Contains(out, "dial failed") {
		t.Fatalf("error text leaked via host-event emitter:\n%s", out)
	}
	if !strings.Contains(out, `"kind":"error"`) {
		t.Fatalf("expected error host event:\n%s", out)
	}
}
