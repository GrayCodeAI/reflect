package verifyloop

import (
	"context"
	"errors"
	"os"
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

func TestNoChecksCannotBecomeAPass(t *testing.T) {
	dir := t.TempDir()
	c := DiscoverCycle(dir, Config{AutoTest: true}, nil)
	for range 2 {
		if got := c.Observe(t.Context(), dir); got != OutcomeNoChecks || c.LastRound().Passed {
			t.Fatalf("outcome=%s, last=%+v", got, c.LastRound())
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"lint":"lint"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c = DiscoverCycle(dir, Config{AutoLint: true, RequireTests: true}, func(context.Context, string, []string) (string, int, error) {
		t.Fatal("ran unrelated lint without required test")
		return "", 0, nil
	})
	if got := c.Observe(t.Context(), dir); got != OutcomeExhausted || !strings.Contains(c.Summary(), "no test command") {
		t.Fatalf("outcome=%s, last=%+v", got, c.LastRound())
	}
}

func TestVerificationCapsStopRemainingCommands(t *testing.T) {
	for _, mode := range []string{"cancelled", "timeout", "wall"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := Config{PerCheckTimeout: 100 * time.Millisecond}
			if mode == "wall" {
				cfg.MaxWallClock = 25 * time.Millisecond
			}
			calls := 0
			c := NewCycle(cfg, []testrunner.Check{fakeLintCheck(), fakeLintCheck()}, func(ctx context.Context, _ string, _ []string) (string, int, error) {
				calls++
				if mode == "cancelled" {
					cancel()
				}
				<-ctx.Done()
				return "done", 0, nil // even a late zero exit is not success
			})
			if got := c.Observe(ctx, t.TempDir()); got != OutcomeExhausted || calls != 1 || c.LastRound().Passed {
				t.Fatalf("outcome=%s, calls=%d, last=%+v", got, calls, c.LastRound())
			}
		})
	}
}

func TestVerificationEvidenceMasksCustomArgumentsAndError(t *testing.T) {
	cfg := Config{RequireTests: true, TestCommand: []string{"test", "--password", "private", "  keep spaces  ", ""}}
	c := DiscoverCycle(t.TempDir(), cfg, func(_ context.Context, _ string, argv []string) (string, int, error) {
		if len(argv) != 5 || argv[3] != "  keep spaces  " || argv[4] != "" {
			t.Fatalf("argv changed: %#v", argv)
		}
		return "Authorization: Bearer secret-text", -1, errors.New("password=private")
	})
	if c.Observe(t.Context(), t.TempDir()) != OutcomeExhausted {
		t.Fatal("launch failure must terminate")
	}
	if got := c.Commands() + c.Summary(); strings.Contains(got, "private") || strings.Contains(got, "secret-text") {
		t.Fatalf("leak: %q", got)
	}
}

func TestVerificationRejectsExplicitlyEmptySuccess(t *testing.T) {
	check := testrunner.Check{Kind: testrunner.KindTest, Framework: testrunner.FrameworkGo, Command: []string{"go", "test", "./..."}}
	res := RunCheck(t.Context(), t.TempDir(), check, time.Second, execReturning("? example.com/p [no test files]", 0, nil))
	if res.Passed || res.ExitCode != 0 || !strings.Contains(res.Error, "no tests") {
		t.Fatalf("%+v", res)
	}
}

func TestVerificationRejectsFailuresHiddenByZeroExit(t *testing.T) {
	for _, tc := range []struct {
		framework testrunner.Framework
		output    string
		pass      bool
	}{
		{testrunner.FrameworkNode, "not ok 1 - broken\n# fail 1", false},
		{testrunner.FrameworkNode, "Tests: 1 failed, 2 passed, 3 total", false},
		{testrunner.FrameworkNode, "ok 1 - handles 1 failed attempt\n# pass 1", true},
		{testrunner.FrameworkNode, "retrying after 1 failed attempt\nTests: 2 passed", true},
		{testrunner.FrameworkGo, "--- FAIL: TestParse (0.00s)", false},
		{testrunner.FrameworkPytest, "==== 1 failed, 2 passed in 0.21s ====", false},
		{testrunner.FrameworkCargo, "test add ... FAILED", false},
		{testrunner.FrameworkBun, "0 pass\n1 fail", false},
	} {
		check := testrunner.Check{Kind: testrunner.KindTest, Framework: tc.framework, Command: []string{"wrapper"}}
		result := RunCheck(t.Context(), t.TempDir(), check, time.Second, execReturning(tc.output, 0, nil))
		if result.Passed != tc.pass || result.ExitCode != 0 || !tc.pass && !strings.Contains(result.Error, "failures") {
			t.Errorf("%q => %+v", tc.output, result)
		}
	}
}

func TestVerificationKeepsLateFailureAndBoundsLogs(t *testing.T) {
	var output boundedBuffer
	for _, part := range []string{"first line\n", strings.Repeat("x", maxCheckOutputBytes*2), "\npassword=private\nparser.go:5 wrong answer\n# fail 1"} {
		if n, err := output.Write([]byte(part)); err != nil || n != len(part) {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	if n := len(output.String()); n > maxCheckOutputBytes+len(outputGap) {
		t.Fatalf("captured %d bytes", n)
	}
	check := testrunner.Check{Kind: testrunner.KindTest, Command: []string{"wrapper"}}
	c := NewCycle(Config{MaxRounds: 1}, []testrunner.Check{check}, execReturning(output.String(), 0, nil))
	if got := c.Observe(t.Context(), t.TempDir()); got != OutcomeExhausted {
		t.Fatalf("outcome=%s", got)
	}
	r := c.LastRound().Checks[0]
	if !r.Truncated || r.Summary != nil || strings.Contains(r.Output, "private") || !strings.Contains(c.Summary(), "parser.go:5") {
		t.Fatalf("unexpected evidence for a truncated failure: %s", c.Summary())
	}
}

func TestVerificationSummaryPreservesFailureWithoutTerminalControls(t *testing.T) {
	c := NewCycle(Config{MaxRounds: 1}, []testrunner.Check{fakeLintCheck()},
		execReturning("pass\x1b[31mword=private\x1b[0m\nparser.go:37 unmatched quote\u202e", 2, nil))
	if got := c.Observe(t.Context(), t.TempDir()); got != OutcomeExhausted {
		t.Fatalf("outcome=%s", got)
	}
	got := c.Summary()
	if strings.ContainsAny(got, "\x1b\u202e") || strings.Contains(got, "private") || strings.Contains(got, "Repair the issue") || !strings.Contains(got, "parser.go:37 unmatched quote") {
		t.Fatalf("summary=%q", got)
	}
}
