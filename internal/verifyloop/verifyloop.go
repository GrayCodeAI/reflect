// Package verifyloop implements the bounded post-edit lint/test fix cycle
// (report P1-5 / G32): after the model edits files, run the project's
// discovered lint command (and, only when explicitly opted in, its test
// command), feed failures back for another fix round, and stop at hard caps.
//
// Contract (exit codes): a check passes iff its process exits 0. Any
// non-zero exit — including "binary not found" (-1) — is a fix-needed
// failure, never a silent pass. Commands are fixed argv lists executed
// without a shell; discovery reuses internal/testrunner, and a project may
// override the lint/test argv explicitly via Config.
//
// Caps are hard, not advisory: MaxRounds bounds fix rounds, MaxWallClock
// bounds the whole cycle, and MaxFeedbackTokens bounds (approximately, at
// ~4 chars/token) how much failure output is fed back across the cycle.
// Exceeding any cap stops the cycle with an OutcomeExhausted outcome and a
// plain-language Summary; the engine may enrich that summary with its
// graceful-exhaustion synthesis when that opt-in is enabled.
package verifyloop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/testrunner"
)

// Hard ceilings applied on top of what settings ask for.
const (
	DefaultMaxRounds          = 3
	MaxRoundsCeiling          = 10
	DefaultMaxWallClock       = 5 * time.Minute
	MaxWallClockCeiling       = 30 * time.Minute
	DefaultMaxFeedbackTokens  = 8000
	MaxFeedbackTokensCeiling  = 32000
	DefaultPerCheckTimeout    = 120 * time.Second
	MaxPerCheckTimeoutCeiling = 10 * time.Minute

	// maxCheckOutputBytes bounds captured output per check so a noisy
	// checker cannot consume unbounded memory.
	maxCheckOutputBytes = 64 << 10
	// feedbackPerCheckRunes bounds one check's output inside feedback text.
	feedbackPerCheckRunes = 4000
)

// Config controls one bounded verification cycle. The zero value is a
// disabled, default-capped config: callers must opt in via AutoLint and/or
// AutoTest before anything runs.
type Config struct {
	// AutoLint runs discovered lint (and typecheck) checks after edits.
	AutoLint bool
	// AutoTest runs discovered test checks after edits. Separate opt-in:
	// test suites are slower and noisier than lint.
	AutoTest bool
	// MaxRounds is the maximum number of failing rounds fed back for a fix
	// (default 3, ceiling 10). A passing round always ends the cycle.
	MaxRounds int
	// MaxWallClock bounds total cycle wall time from the first round
	// (default 5m, ceiling 30m).
	MaxWallClock time.Duration
	// MaxFeedbackTokens approximates the token budget for failure output
	// fed back across the cycle (~4 chars/token; default 8000).
	MaxFeedbackTokens int
	// PerCheckTimeout bounds a single check execution (default 120s).
	PerCheckTimeout time.Duration
	// LintCommand, when set, replaces discovered lint/typecheck checks.
	LintCommand []string
	// TestCommand, when set, replaces discovered test checks.
	TestCommand []string
	// Now overrides the clock (tests). Nil means time.Now.
	Now func() time.Time
}

// Normalized returns the config with defaults and hard ceilings applied.
func (c Config) Normalized() Config {
	out := c
	if out.MaxRounds <= 0 {
		out.MaxRounds = DefaultMaxRounds
	}
	if out.MaxRounds > MaxRoundsCeiling {
		out.MaxRounds = MaxRoundsCeiling
	}
	if out.MaxWallClock <= 0 {
		out.MaxWallClock = DefaultMaxWallClock
	}
	if out.MaxWallClock > MaxWallClockCeiling {
		out.MaxWallClock = MaxWallClockCeiling
	}
	if out.MaxFeedbackTokens <= 0 {
		out.MaxFeedbackTokens = DefaultMaxFeedbackTokens
	}
	if out.MaxFeedbackTokens > MaxFeedbackTokensCeiling {
		out.MaxFeedbackTokens = MaxFeedbackTokensCeiling
	}
	if out.PerCheckTimeout <= 0 {
		out.PerCheckTimeout = DefaultPerCheckTimeout
	}
	if out.PerCheckTimeout > MaxPerCheckTimeoutCeiling {
		out.PerCheckTimeout = MaxPerCheckTimeoutCeiling
	}
	out.LintCommand = cleanArgv(out.LintCommand)
	out.TestCommand = cleanArgv(out.TestCommand)
	return out
}

// Enabled reports whether any post-edit verification is opted in.
func (c Config) Enabled() bool { return c.AutoLint || c.AutoTest }

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// DiscoverChecks returns the checks a cycle should run for root: explicit
// project commands win over testrunner discovery; otherwise lint-typecheck
// checks run only under AutoLint and test checks only under AutoTest.
func DiscoverChecks(root string, cfg Config) ([]testrunner.Check, error) {
	cfg = cfg.Normalized()
	var checks []testrunner.Check
	if cfg.AutoLint {
		if len(cfg.LintCommand) > 0 {
			checks = append(checks, testrunner.Check{
				ID: "project.lint", Name: "Project lint command",
				Command: cfg.LintCommand, Kind: testrunner.KindLint, Framework: testrunner.FrameworkNode,
			})
		}
	}
	if cfg.AutoTest {
		if len(cfg.TestCommand) > 0 {
			checks = append(checks, testrunner.Check{
				ID: "project.test", Name: "Project test command",
				Command: cfg.TestCommand, Kind: testrunner.KindTest, Framework: testrunner.FrameworkNode,
			})
		}
	}
	needDiscover := (cfg.AutoLint && len(cfg.LintCommand) == 0) || (cfg.AutoTest && len(cfg.TestCommand) == 0)
	if !needDiscover {
		return checks, nil
	}
	discovered, err := testrunner.Detect(root)
	if err != nil {
		return checks, err
	}
	for _, chk := range discovered {
		switch chk.Kind {
		case testrunner.KindLint, testrunner.KindTypecheck:
			if cfg.AutoLint && len(cfg.LintCommand) == 0 {
				checks = append(checks, chk)
			}
		case testrunner.KindTest:
			if cfg.AutoTest && len(cfg.TestCommand) == 0 {
				checks = append(checks, chk)
			}
		}
	}
	return checks, nil
}

// ExecFunc runs one check argv in dir and returns its combined output and
// process exit code. A non-ExitError failure (e.g. binary not found) is
// returned as err with exit code -1. It is a seam for tests.
type ExecFunc func(ctx context.Context, dir string, argv []string) (output string, exitCode int, err error)

// DefaultExec executes argv directly (no shell) with bounded output.
func DefaultExec(ctx context.Context, dir string, argv []string) (string, int, error) {
	if len(argv) == 0 {
		return "", -1, fmt.Errorf("verifyloop: empty command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- argv comes from testrunner discovery or explicit project settings; never a shell string
	cmd.Dir = dir
	var buf boundedBuffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	if err == nil {
		return buf.String(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return buf.String(), exitErr.ExitCode(), nil
	}
	return buf.String(), -1, err
}

// CheckResult is one check's outcome under the exit-code contract.
type CheckResult struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Command  string `json:"command"`
	ExitCode int    `json:"exit_code"`
	Passed   bool   `json:"passed"`
	Output   string `json:"output,omitempty"` // redacted, truncated
	Error    string `json:"error,omitempty"`
	Duration string `json:"duration,omitempty"`
}

// RoundResult is one full pass over all checks.
type RoundResult struct {
	Round   int           `json:"round"`
	Passed  bool          `json:"passed"`
	Checks  []CheckResult `json:"checks"`
	Elapsed string        `json:"elapsed,omitempty"`
}

// Outcome is the cycle's instruction after a round.
type Outcome string

const (
	OutcomePassed    Outcome = "passed"     // all checks green; cycle done
	OutcomeFixNeeded Outcome = "fix_needed" // failures; feed back and retry
	OutcomeExhausted Outcome = "exhausted"  // a hard cap stopped the cycle
	OutcomeNoChecks  Outcome = "no_checks"  // nothing discovered/opted in
)

// Cycle is the bounded state machine for one user request's post-edit
// verification. The engine drives it one Observe at a time; RunLoop drives
// it with a fix callback (used by tests and any headless caller).
type Cycle struct {
	cfg           Config
	checks        []testrunner.Check
	execFn        ExecFunc
	startedAt     time.Time
	rounds        int
	feedbackChars int
	last          RoundResult
	stopReason    string
	concluded     bool
}

// NewCycle builds a cycle over checks. cfg is normalized here.
func NewCycle(cfg Config, checks []testrunner.Check, execFn ExecFunc) *Cycle {
	cfg = cfg.Normalized()
	if execFn == nil {
		execFn = DefaultExec
	}
	return &Cycle{cfg: cfg, checks: checks, execFn: execFn, startedAt: cfg.now()}
}

// Checks returns the cycle's check list (may be empty).
func (c *Cycle) Checks() []testrunner.Check { return c.checks }

// RoundsUsed returns failing rounds fed back so far.
func (c *Cycle) RoundsUsed() int { return c.rounds }

// Concluded reports whether the cycle stopped (passed/exhausted/no-checks).
func (c *Cycle) Concluded() bool { return c.concluded }

// StopReason is the plain-language cap reason once exhausted ("" otherwise).
func (c *Cycle) StopReason() string { return c.stopReason }

// LastRound returns the most recent round result.
func (c *Cycle) LastRound() RoundResult { return c.last }

// Observe runs one round of checks and decides what happens next.
//
//   - all pass            -> OutcomePassed (concluded)
//   - fail, caps remain   -> OutcomeFixNeeded; Feedback(round) is the text
//     to show the model on the next turn
//   - fail, cap exceeded  -> OutcomeExhausted (concluded); Summary() is the
//     plain summary to surface
//   - no checks configured -> OutcomeNoChecks (concluded)
func (c *Cycle) Observe(ctx context.Context, dir string) Outcome {
	if c.concluded {
		if c.stopReason != "" {
			return OutcomeExhausted
		}
		return OutcomePassed
	}
	if len(c.checks) == 0 {
		c.concluded = true
		return OutcomeNoChecks
	}
	if c.elapsed() > c.cfg.MaxWallClock {
		return c.exhaust(fmt.Sprintf("wall-clock budget exceeded (%s)", c.cfg.MaxWallClock))
	}

	round := c.runRound(ctx, dir)
	c.last = round
	if round.Passed {
		c.concluded = true
		return OutcomePassed
	}

	c.rounds++
	c.feedbackChars += len(c.Feedback(round))
	switch {
	case c.rounds >= c.cfg.MaxRounds:
		return c.exhaust(fmt.Sprintf("max rounds reached (%d)", c.cfg.MaxRounds))
	case c.elapsed() > c.cfg.MaxWallClock:
		return c.exhaust(fmt.Sprintf("wall-clock budget exceeded (%s)", c.cfg.MaxWallClock))
	case approxTokens(c.feedbackChars) > c.cfg.MaxFeedbackTokens:
		return c.exhaust(fmt.Sprintf("feedback token budget exceeded (~%d tokens)", c.cfg.MaxFeedbackTokens))
	}
	return OutcomeFixNeeded
}

func (c *Cycle) exhaust(reason string) Outcome {
	c.stopReason = reason
	c.concluded = true
	return OutcomeExhausted
}

func (c *Cycle) elapsed() time.Duration {
	return c.cfg.now().Sub(c.startedAt)
}

func (c *Cycle) runRound(ctx context.Context, dir string) RoundResult {
	round := RoundResult{Round: c.rounds + 1}
	round.Passed = true
	for _, chk := range c.checks {
		res := c.runCheck(ctx, dir, chk)
		if !res.Passed {
			round.Passed = false
		}
		round.Checks = append(round.Checks, res)
	}
	round.Elapsed = c.elapsed().Round(time.Millisecond).String()
	return round
}

func (c *Cycle) runCheck(ctx context.Context, dir string, chk testrunner.Check) CheckResult {
	res := CheckResult{
		ID: chk.ID, Name: chk.Name, Kind: string(chk.Kind),
		Command: strings.Join(chk.Command, " "),
	}
	if len(chk.Command) == 0 {
		res.ExitCode = -1
		res.Error = "empty command"
		res.Output = "(no command)"
		return res
	}
	checkCtx, cancel := context.WithTimeout(ctx, c.cfg.PerCheckTimeout)
	defer cancel()
	started := c.cfg.now()
	output, exitCode, err := c.execFn(checkCtx, dir, chk.Command)
	res.Duration = c.cfg.now().Sub(started).Round(time.Millisecond).String()
	if err != nil {
		res.ExitCode = -1
		res.Error = err.Error()
	} else {
		res.ExitCode = exitCode
	}
	// Exit-code contract: pass iff exit 0 and no execution error.
	res.Passed = err == nil && exitCode == 0
	res.Output = Redact(truncateRunes(strings.TrimSpace(output), feedbackPerCheckRunes))
	if res.Output == "" && !res.Passed {
		res.Output = "(no output)"
	}
	return res
}

// Feedback formats a failing round as model-facing fix instructions.
func (c *Cycle) Feedback(round RoundResult) string {
	if round.Passed {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Post-edit verification failed (round %d of %d). Fix the failures below, then finish; verification will run again.\n",
		round.Round, c.cfg.MaxRounds)
	for _, chk := range round.Checks {
		if chk.Passed {
			continue
		}
		fmt.Fprintf(&b, "\n[%s] %s exited %d", chk.Kind, chk.Name, chk.ExitCode)
		if chk.Error != "" {
			fmt.Fprintf(&b, " (%s)", chk.Error)
		}
		b.WriteString(":\n")
		if chk.Output != "" {
			b.WriteString(chk.Output)
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// Summary is the plain-language stop summary (used when exhausted, or as a
// passed/none note). Callers may replace exhausted summaries with a richer
// synthesis; this remains the fallback.
func (c *Cycle) Summary() string {
	var b strings.Builder
	names := make([]string, 0, len(c.checks))
	for _, chk := range c.checks {
		names = append(names, chk.Name)
	}
	switch {
	case len(c.checks) == 0:
		b.WriteString("Post-edit verification: no lint/test checks discovered or opted in; nothing ran.")
	case c.concluded && c.stopReason != "":
		fmt.Fprintf(&b, "Post-edit verification stopped: %s after %d failing round(s) of %d. Checks: %s.\n",
			c.stopReason, c.rounds, c.cfg.MaxRounds, strings.Join(names, ", "))
		if fb := c.Feedback(c.last); fb != "" {
			b.WriteString("Last failures:\n")
			b.WriteString(truncateRunes(fb, 2000))
		}
	case c.last.Passed && c.concluded:
		fmt.Fprintf(&b, "Post-edit verification passed (%s) after %d round(s).", strings.Join(names, ", "), c.rounds+1)
	default:
		fmt.Fprintf(&b, "Post-edit verification in progress: %d round(s) used of %d.", c.rounds, c.cfg.MaxRounds)
	}
	return strings.TrimSpace(b.String())
}

// LoopResult reports a RunLoop run.
type LoopResult struct {
	Outcome Outcome       `json:"outcome"`
	Rounds  int           `json:"rounds_run"`
	History []RoundResult `json:"history,omitempty"`
	Summary string        `json:"summary"`
}

// RunLoop drives a Cycle with a fix callback: run checks; while failing and
// caps allow, call fix(round, feedback) and re-run. fix may be nil only if
// the caller expects an immediate pass; a failure with nil fix exhausts as
// "no fix callback". RunLoop is the headless/test driver; the interactive
// engine instead uses Cycle directly (the model is the fix callback).
func RunLoop(ctx context.Context, dir string, cfg Config, checks []testrunner.Check, execFn ExecFunc, fix func(ctx context.Context, round int, feedback string) error) (LoopResult, error) {
	cycle := NewCycle(cfg, checks, execFn)
	var history []RoundResult
	for {
		outcome := cycle.Observe(ctx, dir)
		if len(cycle.checks) > 0 {
			history = append(history, cycle.last)
		}
		switch outcome {
		case OutcomePassed, OutcomeNoChecks:
			return LoopResult{Outcome: outcome, Rounds: len(history), History: history, Summary: cycle.Summary()}, nil
		case OutcomeExhausted:
			return LoopResult{Outcome: outcome, Rounds: len(history), History: history, Summary: cycle.Summary()}, nil
		case OutcomeFixNeeded:
			if fix == nil {
				cycle.exhaust("no fix callback available")
				return LoopResult{Outcome: OutcomeExhausted, Rounds: len(history), History: history, Summary: cycle.Summary()}, nil
			}
			if err := fix(ctx, cycle.rounds, cycle.Feedback(cycle.last)); err != nil {
				return LoopResult{Outcome: OutcomeExhausted, Rounds: len(history), History: history, Summary: cycle.Summary()}, err
			}
		}
	}
}

func approxTokens(chars int) int { return (chars + 3) / 4 }

func cleanArgv(argv []string) []string {
	var out []string
	for _, a := range argv {
		a = strings.TrimSpace(a)
		if a == "" || strings.ContainsAny(a, "\x00\n\r") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "\n... (truncated)"
}

var (
	// Authorization headers carry "Bearer <token>" as a two-token value;
	// consume both so the token never survives redaction.
	authorizationPattern = regexp.MustCompile(`(?i)\b(authorization)(\s*[:=]\s*)(?:Bearer\s+)?\S+`)
	bearerPattern        = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	secretPattern        = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth[_-]?token|password|passwd|secret)\b(\s*[:=]\s*)\S+`)
)

// Redact replaces obvious credential values in checker/boot output before it
// is fed back to the model or written to evidence artifacts. This mirrors
// the engine's tool-result redaction at a smaller scale (the engine still
// redacts again on the way into the transcript).
func Redact(s string) string {
	s = authorizationPattern.ReplaceAllString(s, "${1}${2}[REDACTED]")
	s = bearerPattern.ReplaceAllString(s, "Bearer [REDACTED]")
	s = secretPattern.ReplaceAllString(s, "${1}${2}[REDACTED]")
	return s
}

// Snippet redacts and truncates text for evidence artifacts.
func Snippet(s string, maxRunes int) string {
	return truncateRunes(Redact(strings.TrimSpace(s)), maxRunes)
}

type boundedBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	remaining := maxCheckOutputBytes - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *boundedBuffer) String() string {
	s := b.buf.String()
	if b.truncated {
		s += "\n... (output truncated)"
	}
	return s
}
