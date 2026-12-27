package safety

import (
	"context"
	"testing"
	"time"
)

func TestPromptTimeout(t *testing.T) {
	for name, tc := range map[string]struct {
		timeout time.Duration
		cancel  time.Duration // when the turn ends
		want    string
	}{
		"nobody answers":            {10 * time.Millisecond, time.Minute, "Permission prompt timed out."},
		"no limit, the turn ends":   {-1, 50 * time.Millisecond, "Permission prompt cancelled."},
		"default limit is long too": {0, 50 * time.Millisecond, "Permission prompt cancelled."},
	} {
		t.Run(name, func(t *testing.T) {
			pe := NewPermissionEngine()
			pe.PromptTimeout = tc.timeout
			var asked PermissionRequest
			pe.PromptFn = func(req PermissionRequest) { asked = req }
			ctx, cancel := context.WithTimeout(t.Context(), tc.cancel)
			defer cancel()
			got := pe.promptDecision(ctx, ToolCallInfo{ID: "1", Name: "Bash", Args: map[string]any{"command": "make"}})
			if got.Outcome != DecisionDeny || got.Message != tc.want {
				t.Fatalf("decision %+v, want %q", got, tc.want)
			}
			if asked.Args["command"] != "make" {
				t.Fatalf("the host got the input %v", asked.Args)
			}
		})
	}
}
