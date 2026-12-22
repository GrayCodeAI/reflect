package oteltrace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
)

// docs/monitoring-guide.md tells users to set
// OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 and to list several
// headers in OTEL_EXPORTER_OTLP_HEADERS.
func TestTracesReachTheDocumentedEndpoint(t *testing.T) {
	before := otel.GetTracerProvider()
	defer otel.SetTracerProvider(before)

	for name, path := range map[string]string{"host and port": "", "with a path": "/otlp/"} {
		t.Run(name, func(t *testing.T) {
			requests := make(chan *http.Request, 1)
			collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				select {
				case requests <- r:
				default:
				}
			}))
			defer collector.Close()
			t.Setenv("REFLECT_ENABLE_TELEMETRY", "1")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL+path)
			t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer abc,X-Tenant=dev,X-Region=eu")

			providers, err := InitTelemetry(DefaultTelemetryConfig())
			if err != nil {
				t.Fatal(err)
			}
			_, span := NewTracer().StartSpan(context.Background(), "agent_loop")
			span.Finish()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := providers.Shutdown(ctx); err != nil {
				t.Errorf("export: %v", err)
			}
			select {
			case r := <-requests:
				want := "/v1/traces"
				if path != "" {
					want = "/otlp/v1/traces"
				}
				if r.URL.Path != want {
					t.Errorf("traces were sent to %s, want %s", r.URL.Path, want)
				}
				for key, value := range map[string]string{"Authorization": "Bearer abc", "X-Tenant": "dev", "X-Region": "eu"} {
					if got := r.Header.Get(key); got != value {
						t.Errorf("header %s = %q, want %q", key, got, value)
					}
				}
			default:
				t.Error("no traces arrived")
			}
		})
	}
}
