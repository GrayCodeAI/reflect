package gateway

import (
	"context"
	"testing"
)

func TestDeepSeekFacadeWrappers(t *testing.T) {
	val, reason, ok := NormalizeAPIKey("  sk-test-valid-123  ")
	if !ok || reason != "" || val != "sk-test-valid-123" {
		t.Fatalf("NormalizeAPIKey valid = (%q, %q, %v)", val, reason, ok)
	}
	_, badReason, badOK := NormalizeAPIKey("sk-bad\nline")
	if badOK || badReason == "" {
		t.Fatalf("expected newline API key rejection, got (%q, %v)", badReason, badOK)
	}
	env := CollectHostEnvironment(context.Background())
	if env.OSName == "" || env.AppArch == "" {
		t.Fatalf("CollectHostEnvironment missing basic host fields: %+v", env)
	}
}
