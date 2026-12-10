package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

// writeEngineStatefulLint writes the same style of stateful fake-lint
// script used by the verifyloop tests: fails (exit 3) for the first
// failUntil runs counted in counterPath, then passes.
func writeEngineStatefulLint(t *testing.T, dir, failUntil string) (script, counter string) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	script = filepath.Join(dir, "fake-lint.sh")
	counter = filepath.Join(dir, "lint-count")
	body := "#!/bin/sh\n" +
		"c=$(cat \"$1\" 2>/dev/null || echo 0)\n" +
		"c=$((c+1))\n" +
		"printf %s \"$c\" > \"$1\"\n" +
		"if [ \"$c\" -le \"$2\" ]; then echo \"lint error: engine bad thing (attempt $c)\"; exit 3; fi\n" +
		"echo \"lint clean\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, counter
}

func TestPostEditVerifyDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	script, counter := writeEngineStatefulLint(t, dir, "1")
	sess := NewSessionWithClient(NewMockClientForTest(), "test", "test-model", "", nil, false)
	sess.SetWorkingDir(dir)

	var cycle *verifyloop.Cycle
	outcome, _ := sess.postEditVerify(context.Background(), &cycle)
	if outcome != verifyloop.OutcomeNoChecks {
		t.Fatalf("outcome = %v, want no_checks when auto_lint/auto_test unset", outcome)
	}
	if cycle != nil {
		t.Fatal("disabled verify must not create a cycle")
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("disabled verify must not execute the lint command")
	}
	_ = script
}

func TestPostEditVerifyFixNeededThenPassed(t *testing.T) {
	dir := t.TempDir()
	script, counter := writeEngineStatefulLint(t, dir, "1")
	sess := NewSessionWithClient(NewMockClientForTest(), "test", "test-model", "", nil, false)
	sess.SetWorkingDir(dir)
	sess.SetVerifyLoopConfig(verifyloop.Config{
		AutoLint:    true,
		LintCommand: []string{"sh", script, counter, "1"},
	})

	var cycle *verifyloop.Cycle
	outcome, round := sess.postEditVerify(context.Background(), &cycle)
	if outcome != verifyloop.OutcomeFixNeeded {
		t.Fatalf("first outcome = %v, want fix_needed", outcome)
	}
	if round.Passed || !strings.Contains(cycle.Feedback(round), "lint error") {
		t.Fatalf("feedback = %q", cycle.Feedback(round))
	}

	// Model "fixes" (script now passes on attempt 2): recheck passes.
	outcome, round = sess.postEditVerify(context.Background(), &cycle)
	if outcome != verifyloop.OutcomePassed || !round.Passed {
		t.Fatalf("second outcome = %v round=%+v, want passed", outcome, round)
	}
}

func TestPostEditVerifyCapExceededSummary(t *testing.T) {
	dir := t.TempDir()
	script, counter := writeEngineStatefulLint(t, dir, "99") // never passes
	sess := NewSessionWithClient(NewMockClientForTest(), "test", "test-model", "", nil, false)
	sess.SetWorkingDir(dir)
	sess.SetVerifyLoopConfig(verifyloop.Config{
		AutoLint:    true,
		MaxRounds:   2,
		LintCommand: []string{"sh", script, counter, "99"},
	})

	var cycle *verifyloop.Cycle
	if got, _ := sess.postEditVerify(context.Background(), &cycle); got != verifyloop.OutcomeFixNeeded {
		t.Fatalf("first outcome = %v", got)
	}
	got, _ := sess.postEditVerify(context.Background(), &cycle)
	if got != verifyloop.OutcomeExhausted {
		t.Fatalf("second outcome = %v, want exhausted at cap=2", got)
	}
	summary := sess.verifyExhaustionSummary(context.Background(), cycle)
	if !strings.Contains(summary, "max rounds") {
		t.Fatalf("plain summary must name the cap, got:\n%s", summary)
	}
	// Counter proves the loop stopped: exactly 2 runs, a third Observe on a
	// concluded cycle must not execute again.
	if got, _ := sess.postEditVerify(context.Background(), &cycle); got != verifyloop.OutcomeExhausted {
		t.Fatalf("concluded cycle outcome = %v", got)
	}
	data, _ := os.ReadFile(counter)
	if strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("lint ran %q times, want exactly 2 (cap)", strings.TrimSpace(string(data)))
	}
}
