package cmd

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/taskruntime"
)

// formatBackgroundTaskRows renders simple agent/shell rows (name, status,
// duration) for the /tasks view. Tasks are sorted by start time then ID so
// the output is deterministic. It returns "" when there are no tasks.
func formatBackgroundTaskRows(tasks []*taskruntime.Task, now time.Time) string {
	if len(tasks) == 0 {
		return ""
	}
	sorted := append([]*taskruntime.Task(nil), tasks...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].StartedAt.Equal(sorted[j].StartedAt) {
			return sorted[i].StartedAt.Before(sorted[j].StartedAt)
		}
		return sorted[i].ID < sorted[j].ID
	})

	var b strings.Builder
	b.WriteString("Background tasks:\n")
	for _, t := range sorted {
		label := strings.TrimSpace(t.Prompt)
		if label == "" {
			label = t.ID
		}
		if r := []rune(label); len(r) > 60 {
			label = string(r[:60]) + "…"
		}
		b.WriteString(fmt.Sprintf("  %s [%s/%s] %s (%s)\n", t.ID, t.Kind, t.Status, label, taskDuration(t, now)))
	}
	return b.String()
}

// taskDuration returns the task's elapsed (running) or total (finished)
// duration, rounded to milliseconds.
func taskDuration(t *taskruntime.Task, now time.Time) string {
	end := t.DoneAt
	if end.IsZero() {
		end = now
	}
	d := end.Sub(t.StartedAt)
	if d < 0 {
		d = 0
	}
	return d.Round(time.Millisecond).String()
}
