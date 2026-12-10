package verifyloop

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/testrunner"
)

func fakeLintCheck() testrunner.Check {
	return testrunner.Check{ID: "fake.lint", Name: "Fake lint", Command: []string{"fake-lint"}, Kind: testrunner.KindLint, Framework: testrunner.FrameworkGo}
}

func execReturning(output string, exitCode int, err error) ExecFunc {
	return func(ctx context.Context, dir string, argv []string) (string, int, error) {
		return output, exitCode, err
	}
}

// writeStatefulLintScript writes a /bin/sh lint stand-in that fails (exit 3)
// for the first failUntil invocations recorded in counterPath, then passes.
// This simulates "lint fails, model fixes, lint passes" without a model.
func writeStatefulLintScript(t *testing.T, dir, failUntil string) (script, counter string) {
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
		"if [ \"$c\" -le \"$2\" ]; then echo \"lint error: bad thing (attempt $c)\"; exit 3; fi\n" +
		"echo \"lint clean\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, counter
}

func counterValue(t *testing.T, counter string) string {
	t.Helper()
	data, err := os.ReadFile(counter)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func TestExitCodeContract(t *testing.T) {
	ctx := context.Background()

	// Exit 0 passes.
	c := NewCycle(Config{}, []testrunner.Check{fakeLintCheck()}, execReturning("all good", 0, nil))
	if got := c.Observe(ctx, t.TempDir()); got != OutcomePassed {
		t.Fatalf("exit 0 outcome = %v, want passed", got)
	}
	if !c.LastRound().Passed || c.LastRound().Checks[0].ExitCode != 0 {
		t.Fatalf("exit 0 round = %+v", c.LastRound())
	}

	// Non-zero exit is fix-needed, with the code in the feedback.
	c = NewCycle(Config{AutoLint: true}, []testrunner.Check{fakeLintCheck()}, execReturning("bad thing", 3, nil))
	if got := c.Observe(ctx, t.TempDir()); got != OutcomeFixNeeded {
		t.Fatalf("exit 3 outcome = %v, want fix_needed", got)
	}
	chk := c.LastRound().Checks[0]
	if chk.Passed || chk.ExitCode != 3 {
		t.Fatalf("exit 3 check = %+v", chk)
	}
	fb := c.Feedback(c.LastRound())
	if !strings.Contains(fb, "exited 3") || !strings.Contains(fb, "bad thing") {
		t.Fatalf("feedback missing exit code/output:\n%s", fb)
	}

	// Binary-not-found style error: exit -1, still a failure, never a pass.
	c = NewCycle(Config{}, []testrunner.Check{fakeLintCheck()}, execReturning("", -1, errors.New("exec: \"fake-lint\": executable file not found")))
	if got := c.Observe(ctx, t.TempDir()); got == OutcomePassed {
		t.Fatalf("exec error must not pass")
	}
	chk = c.LastRound().Checks[0]
	if chk.Passed || chk.ExitCode != -1 || chk.Error == "" {
		t.Fatalf("exec-error check = %+v", chk)
	}
}

func TestLintFailsThenPassesWithinCap(t *testing.T) {
	dir := t.TempDir()
	script, counter := writeStatefulLintScript(t, dir, "2")
	checks := []testrunner.Check{{
		ID: "fixture.lint", Name: "Fixture lint",
		Command: []string{"sh", script, counter, "2"},
		Kind:    testrunner.KindLint, Framework: testrunner.FrameworkGo,
	}}
	fixCalls := 0
	res, err := RunLoop(context.Background(), dir, Config{AutoLint: true, MaxRounds: 3}, checks, nil,
		func(ctx context.Context, round int, feedback string) error {
			fixCalls++
			if !strings.Contains(feedback, "lint error") {
				t.Fatalf("fix feedback round %d missing lint error:\n%s", round, feedback)
			}
			return nil // the script "passes" on its 3rd run, as if fixed
		})
	if err != nil {
		t.Fatalf("RunLoop: %v", err)
	}
	if res.Outcome != OutcomePassed {
		t.Fatalf("outcome = %v, summary %q", res.Outcome, res.Summary)
	}
	if res.Rounds != 3 || fixCalls != 2 {
		t.Fatalf("rounds=%d fixCalls=%d, want 3 runs / 2 fixes", res.Rounds, fixCalls)
	}
	if counterValue(t, counter) != "3" {
		t.Fatalf("lint ran %s times, want 3", counterValue(t, counter))
	}
}

func TestCapExceededStopsLoop(t *testing.T) {
	dir := t.TempDir()
	script, counter := writeStatefulLintScript(t, dir, "99") // never passes
	checks := []testrunner.Check{{
		ID: "fixture.lint", Name: "Fixture lint",
		Command: []string{"sh", script, counter, "99"},
		Kind:    testrunner.KindLint, Framework: testrunner.FrameworkGo,
	}}
	fixCalls := 0
	res, err := RunLoop(context.Background(), dir, Config{AutoLint: true, MaxRounds: 3}, checks, nil,
		func(ctx context.Context, round int, feedback string) error { fixCalls++; return nil })
	if err != nil {
		t.Fatalf("RunLoop: %v", err)
	}
	if res.Outcome != OutcomeExhausted {
		t.Fatalf("outcome = %v, want exhausted", res.Outcome)
	}
	if res.Rounds != 3 || fixCalls != 2 {
		t.Fatalf("rounds=%d fixCalls=%d, want cap of 3 runs / 2 fixes", res.Rounds, fixCalls)
	}
	if counterValue(t, counter) != "3" {
		t.Fatalf("lint ran %s times after cap, want exactly 3 (loop must stop)", counterValue(t, counter))
	}
	if !strings.Contains(res.Summary, "max rounds") {
		t.Fatalf("summary must name the cap:\n%s", res.Summary)
	}
}

func TestWallClockCapStopsCycle(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	cfg := Config{AutoLint: true, MaxRounds: 5, MaxWallClock: time.Minute, Now: func() time.Time { return now }}
	advancing := ExecFunc(func(ctx context.Context, dir string, argv []string) (string, int, error) {
		now = now.Add(2 * time.Hour) // each check blows the whole budget
		return "still bad", 1, nil
	})
	c := NewCycle(cfg, []testrunner.Check{fakeLintCheck()}, advancing)
	if got := c.Observe(context.Background(), t.TempDir()); got != OutcomeExhausted {
		t.Fatalf("outcome = %v, want exhausted (wall clock)", got)
	}
	if !strings.Contains(c.StopReason(), "wall-clock") {
		t.Fatalf("stop reason = %q", c.StopReason())
	}
	if c.RoundsUsed() != 1 {
		t.Fatalf("rounds used = %d, want 1", c.RoundsUsed())
	}
}

func TestFeedbackTokenBudgetStopsCycle(t *testing.T) {
	cfg := Config{AutoLint: true, MaxRounds: 5, MaxFeedbackTokens: 10}
	c := NewCycle(cfg, []testrunner.Check{fakeLintCheck()}, execReturning(strings.Repeat("noisy failure line\n", 500), 1, nil))
	if got := c.Observe(context.Background(), t.TempDir()); got != OutcomeExhausted {
		t.Fatalf("outcome = %v, want exhausted (token budget)", got)
	}
	if !strings.Contains(c.StopReason(), "token budget") {
		t.Fatalf("stop reason = %q", c.StopReason())
	}
}

func TestNoChecksOutcome(t *testing.T) {
	c := NewCycle(Config{}, nil, nil)
	if got := c.Observe(context.Background(), t.TempDir()); got != OutcomeNoChecks {
		t.Fatalf("outcome = %v, want no_checks", got)
	}
	if !c.Concluded() {
		t.Fatal("no-checks cycle must conclude")
	}
}

func TestNormalizedDefaultsAndCeilings(t *testing.T) {
	d := Config{}.Normalized()
	if d.MaxRounds != 3 || d.MaxWallClock != 5*time.Minute || d.MaxFeedbackTokens != 8000 || d.PerCheckTimeout != 120*time.Second {
		t.Fatalf("defaults = %+v", d)
	}
	c := Config{MaxRounds: 99, MaxWallClock: 24 * time.Hour, MaxFeedbackTokens: 1 << 30}.Normalized()
	if c.MaxRounds != MaxRoundsCeiling || c.MaxWallClock != MaxWallClockCeiling || c.MaxFeedbackTokens != MaxFeedbackTokensCeiling {
		t.Fatalf("ceilings not applied: %+v", c)
	}
	if (Config{}).Enabled() {
		t.Fatal("zero config must be disabled")
	}
}

func TestDiscoverChecksOptInGating(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := `{"scripts":{"test":"vitest run","lint":"eslint .","typecheck":"tsc --noEmit"}}`
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(pkg), 0o644); err != nil {
		t.Fatal(err)
	}

	kinds := func(checks []testrunner.Check) map[testrunner.Kind]int {
		out := map[testrunner.Kind]int{}
		for _, c := range checks {
			out[c.Kind]++
		}
		return out
	}

	// Default (both off): nothing discovered.
	checks, err := DiscoverChecks(root, Config{})
	if err != nil || len(checks) != 0 {
		t.Fatalf("default discovery = %+v, %v", checks, err)
	}

	// Lint opt-in: lint + typecheck (go vet, npm lint, npm typecheck), no tests.
	checks, err = DiscoverChecks(root, Config{AutoLint: true})
	if err != nil {
		t.Fatal(err)
	}
	k := kinds(checks)
	if k[testrunner.KindLint] == 0 || k[testrunner.KindTest] != 0 {
		t.Fatalf("auto_lint kinds = %v checks=%+v", k, checks)
	}

	// Test-only opt-in must not pull in lint.
	checks, err = DiscoverChecks(root, Config{AutoTest: true})
	if err != nil {
		t.Fatal(err)
	}
	k = kinds(checks)
	if k[testrunner.KindTest] == 0 || k[testrunner.KindLint] != 0 || k[testrunner.KindTypecheck] != 0 {
		t.Fatalf("auto_test kinds = %v checks=%+v", k, checks)
	}

	// Explicit lint command replaces discovered lint entirely.
	checks, err = DiscoverChecks(root, Config{AutoLint: true, LintCommand: []string{"sh", "my-lint.sh"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 1 || checks[0].ID != "project.lint" {
		t.Fatalf("explicit lint checks = %+v", checks)
	}
}

func TestRedactSecretsInFeedback(t *testing.T) {
	c := NewCycle(Config{}, []testrunner.Check{fakeLintCheck()},
		execReturning("api_key=supersecret123\nAuthorization: Bearer abcdef999\nplain failure", 1, nil))
	c.Observe(context.Background(), t.TempDir())
	fb := c.Feedback(c.LastRound())
	if strings.Contains(fb, "supersecret123") || strings.Contains(fb, "abcdef999") {
		t.Fatalf("feedback leaked a secret:\n%s", fb)
	}
	if !strings.Contains(fb, "[REDACTED]") || !strings.Contains(fb, "plain failure") {
		t.Fatalf("feedback redaction wrong:\n%s", fb)
	}
	if got := Redact("password=hunter2"); strings.Contains(got, "hunter2") {
		t.Fatalf("Redact leaked: %q", got)
	}
}
