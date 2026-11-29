package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/jobs"
)

func resetJobsRegistryForSafety(t *testing.T) {
	t.Helper()
	orig := jobsRegistry
	jobsRegistry = jobs.NewRegistry()
	t.Cleanup(func() { jobsRegistry = orig })
}

func TestJobsEnforcesShellSafety(t *testing.T) {
	resetJobsRegistryForSafety(t)
	tool := JobsTool{}
	ctx := context.Background()

	if _, err := tool.Execute(ctx, json.RawMessage(`{"action":"run","command":"rm -rf /"}`)); err == nil {
		t.Fatal("expected destructive command to be blocked")
	} else if !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("expected blocked error, got %v", err)
	}
	if got := len(jobsRegistry.List("")); got != 0 {
		t.Fatalf("destructive command started a job: %d", got)
	}

	if _, err := tool.Execute(ctx, json.RawMessage(`{"action":"run","command":"echo $(rm -rf /tmp)"}`)); err == nil {
		t.Fatal("expected command substitution to be blocked")
	}
}
