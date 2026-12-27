package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/taskruntime"
)

func TestWaitTasksAndKillMonitor(t *testing.T) {
	// Start a short-lived monitor
	input, _ := json.Marshal(map[string]any{
		"command":           "echo mon-line; sleep 0.2; echo done",
		"max_runtime_sec":   10,
		"max_lines_per_sec": 100,
		"description":       "test mon",
	})
	out, err := (MonitorTool{}).Execute(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	// parse task_id from output
	// format: ... task_id=mon_...
	id := ""
	for _, part := range splitFields(out) {
		if len(part) > 8 && part[:8] == "task_id=" {
			id = part[8:]
			break
		}
	}
	if id == "" {
		// fallback: find mon_
		for _, part := range splitFields(out) {
			if len(part) > 4 && part[:4] == "mon_" {
				id = part
				break
			}
		}
	}
	if id == "" {
		t.Fatalf("no task_id in %q", out)
	}

	waitIn, _ := json.Marshal(map[string]any{"task_id": id, "timeout_sec": 5})
	result, err := (WaitTasksTool{}).Execute(context.Background(), waitIn)
	if err != nil {
		t.Fatal(err)
	}
	if result == "" {
		t.Fatal("empty wait result")
	}

	// kill non-existent
	killIn, _ := json.Marshal(map[string]any{"task_id": "nope"})
	if _, err := (KillTaskTool{}).Execute(context.Background(), killIn); err == nil {
		t.Fatal("expected error for missing task")
	}
}

func TestBackgroundBashKeepsTheEndOfItsOutput(t *testing.T) {
	ctx := WithToolContext(t.Context(), &ToolContext{WorkingDir: t.TempDir()})
	for run := range 40 {
		started, err := (BashTool{}).Execute(ctx, json.RawMessage(`{"command":"seq 1 9000; echo FAIL: 3 tests","run_in_background":true}`))
		if err != nil {
			t.Fatal(err)
		}
		id := strings.TrimSuffix(strings.Fields(started)[3], ".")
		task, _ := getBackgroundTask(id)
		<-task.done
		if status, out := task.snapshot(); status != "completed" || !strings.HasSuffix(strings.TrimSpace(out), "FAIL: 3 tests") {
			t.Fatalf("run %d is %s, its output ends with %q", run, status, out[max(0, len(out)-30):])
		}
	}
}

func TestTaskOutputUnifiedShell(t *testing.T) {
	id, err := startBackgroundBash(context.Background(), "echo hello-unified", "bash", []string{"-c", "echo hello-unified"})
	if err != nil {
		t.Fatal(err)
	}
	// wait for completion
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if tsk, ok := taskruntime.Default.Get(id); ok && tsk.Status != taskruntime.StatusRunning {
			break
		}
		if bt, ok := getBackgroundTask(id); ok {
			select {
			case <-bt.done:
				goto done
			default:
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
done:
	in, _ := json.Marshal(map[string]any{"task_id": id})
	out, err := (TaskOutputTool{}).Execute(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if out == "" {
		t.Fatal("empty output")
	}
}

func TestCronCreateWithLimits(t *testing.T) {
	globalCronScheduler = &CronScheduler{jobs: make(map[string]*CronJob)}
	in, _ := json.Marshal(map[string]any{
		"schedule":       "*/5 * * * *",
		"prompt":         "check",
		"max_runs":       3,
		"expires_in_sec": 3600,
	})
	out, err := (CronCreateTool{}).Execute(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if out == "" {
		t.Fatal("empty")
	}
	jobs := globalCronScheduler.List()
	if len(jobs) != 1 || jobs[0].MaxRuns != 3 {
		t.Fatalf("jobs=%+v", jobs)
	}
	// tick to max
	id := jobs[0].ID
	if globalCronScheduler.TickRun(id) {
		t.Fatal("should not delete on first run")
	}
	globalCronScheduler.TickRun(id)
	if !globalCronScheduler.TickRun(id) {
		t.Fatal("should delete on max runs")
	}
	if len(globalCronScheduler.List()) != 0 {
		t.Fatal("expected empty after max runs")
	}
}

func splitFields(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ' ' || r == '\n' || r == '\t' || r == '"' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func startMonitor(t *testing.T, dir, command string, maxRuntimeSec int) (string, error) {
	t.Helper()
	input, _ := json.Marshal(map[string]any{"command": command, "max_runtime_sec": maxRuntimeSec})
	ctx := WithToolContext(context.Background(), &ToolContext{WorkingDir: dir})
	out, err := (MonitorTool{}).Execute(ctx, input)
	if err != nil {
		return "", err
	}
	_, id, _ := strings.Cut(out, "task_id=")
	return strings.Fields(id)[0], nil
}

// The commands are harmless on purpose: without the check they would run.
func TestMonitorRefusesWhatBashRefuses(t *testing.T) {
	for _, command := range []string{"eval true", "echo $(true)"} {
		if err := validateShellCommand(context.Background(), command); err == nil {
			t.Fatalf("Bash accepts %q", command)
		}
		if _, err := startMonitor(t, t.TempDir(), command, 1); err == nil {
			t.Errorf("Monitor ran %q", command)
		}
	}
}

func TestMonitorHidesProviderKeys(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "made-up-key")
	id, err := startMonitor(t, t.TempDir(), `[ -z "$ANTHROPIC_API_KEY" ] && echo clean || echo leaked`, 10)
	if err != nil {
		t.Fatal(err)
	}
	taskruntime.Default.WaitIDs([]string{id}, 10*time.Second)
	if task, _ := taskruntime.Default.Get(id); strings.TrimSpace(task.Output) != "clean" {
		t.Fatalf("output = %q, want clean", task.Output)
	}
}

func TestMonitorStopsTheWholeCommandAndKeepsItsOutput(t *testing.T) {
	for _, tt := range []struct {
		name          string
		maxRuntimeSec int
		stop          func(id string) error
	}{
		{"killed", 60, func(id string) error { return killTask(context.Background(), id) }},
		{"out of time", 1, func(string) error { return nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			beat := filepath.Join(dir, "beat")
			t.Cleanup(func() {
				_ = os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600)
				time.Sleep(200 * time.Millisecond)
			})
			id, err := startMonitor(t, dir, "echo ready; while [ ! -e stop ] && [ $SECONDS -lt 60 ]; do echo x >> beat; sleep 0.05; done | cat", tt.maxRuntimeSec)
			if err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(beat); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("command did not start")
				}
			}
			if err := tt.stop(id); err != nil {
				t.Fatal(err)
			}
			taskruntime.Default.WaitIDs([]string{id}, 10*time.Second)
			task, _ := taskruntime.Default.Get(id)
			if task.Status != taskruntime.StatusKilled || !strings.Contains(task.Output, "ready") {
				t.Errorf("status=%s output=%q, want killed with the output so far", task.Status, task.Output)
			}
			before, _ := os.ReadFile(beat)
			time.Sleep(500 * time.Millisecond)
			if after, _ := os.ReadFile(beat); len(after) != len(before) {
				t.Error("the command is still running")
			}
		})
	}
}
