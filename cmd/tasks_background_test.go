package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/taskruntime"
)

func TestFormatBackgroundTaskRowsEmpty(t *testing.T) {
	if got := formatBackgroundTaskRows(nil, time.Now()); got != "" {
		t.Errorf("empty task list must render empty (unchanged /tasks output), got %q", got)
	}
}

func TestFormatBackgroundTaskRowsSortedWithDuration(t *testing.T) {
	start := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	tasks := []*taskruntime.Task{
		{ID: "agent-2", Kind: taskruntime.KindAgent, Prompt: "review the diff", Status: taskruntime.StatusRunning, StartedAt: start.Add(2 * time.Second)},
		{ID: "agent-1", Kind: taskruntime.KindAgent, Prompt: "fix the tests", Status: taskruntime.StatusCompleted, StartedAt: start, DoneAt: start.Add(3 * time.Second)},
	}
	got := formatBackgroundTaskRows(tasks, start.Add(10*time.Second))

	if !strings.HasPrefix(got, "Background tasks:\n") {
		t.Fatalf("missing header:\n%s", got)
	}
	// Sorted by start: agent-1 first, with its total duration.
	idx1 := strings.Index(got, "agent-1")
	idx2 := strings.Index(got, "agent-2")
	if idx1 < 0 || idx2 < 0 || idx1 > idx2 {
		t.Fatalf("rows out of order:\n%s", got)
	}
	if !strings.Contains(got, "[agent/completed] fix the tests (3s)") {
		t.Errorf("completed row missing name/status/duration:\n%s", got)
	}
	// Running task duration is measured to `now` (10s - 2s = 8s).
	if !strings.Contains(got, "[agent/running] review the diff (8s)") {
		t.Errorf("running row missing name/status/duration:\n%s", got)
	}
}
