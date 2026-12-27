package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

// Bounded post-edit verification (P1-5 / G32), engine side.
//
// Shape (Aider-style, concepts only): when the model edits files and then
// tries to finish its turn, the engine runs the discovered lint checks
// (auto_lint) and — only when separately opted in — test checks
// (auto_test) via internal/verifyloop on top of internal/testrunner
// discovery. Failures are appended to the transcript as a user message and
// the agent loop continues, so the model fixes them in the next turn and
// verification re-runs. Hard caps (rounds / wall-clock / feedback tokens)
// live in verifyloop.Config; exceeding one concludes the cycle and surfaces
// a summary — the graceful-exhaustion synthesis when that env opt-in is
// on, otherwise the verifyloop plain summary.
//
// Everything is opt-in: the zero config (auto_lint/auto_test unset or
// false) never discovers, executes, or appends anything.

func (s *Session) SetVerifyLoopConfig(cfg verifyloop.Config) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.verifyCfg = cfg.Normalized()
}

func (s *Session) VerifyLoopConfig() verifyloop.Config {
	if s == nil {
		return verifyloop.Config{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.verifyCfg.Normalized()
}

// verifyLoopEnabled reports whether post-edit verification may run at all.
func (s *Session) verifyLoopEnabled() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	cfg := s.verifyCfg
	s.mu.RUnlock()
	return cfg.Enabled()
}

// postEditVerify runs one verification round for the current request,
// lazily creating the cycle (with testrunner-discovered checks) on first
// use. The caller owns the *cycle across turns of one request and decides
// what to do with the outcome (feed back / finish / surface summary).
func (s *Session) postEditVerify(ctx context.Context, cycle **verifyloop.Cycle) (verifyloop.Outcome, verifyloop.RoundResult) {
	if !s.verifyLoopEnabled() {
		return verifyloop.OutcomeNoChecks, verifyloop.RoundResult{}
	}
	if *cycle == nil {
		*cycle = s.newVerifyCycle()
	}
	outcome := (*cycle).Observe(ctx, s.verifyDir())
	return outcome, (*cycle).LastRound()
}

func (s *Session) verifyDir() string {
	dir := s.configuredWorkingDir()
	if dir == "" {
		dir = s.WorkingDir()
	}
	return dir
}

func (s *Session) newVerifyCycle() *verifyloop.Cycle {
	return verifyloop.DiscoverCycle(s.verifyDir(), s.VerifyLoopConfig(), s.runVerifyCheck)
}

func (s *Session) runVerifyCheck(ctx context.Context, dir string, argv []string) (string, int, error) {
	// The user's opt-in authorizes the fixed runner argv. Still honor dry
	// runs, managed restrictions and explicit command denials on every retry.
	d := s.PermSvc().EvaluateTool(ctx, safety.ToolCallInfo{
		Name: "Bash", Args: map[string]any{"command": strings.Join(argv, " ")},
	})
	if d.Outcome == safety.DecisionDeny {
		return "", -1, fmt.Errorf("verification denied by policy (%s)", d.Reason)
	}
	if s.verifyExec != nil {
		return s.verifyExec(ctx, dir, argv)
	}
	return verifyloop.DefaultExec(ctx, dir, argv)
}

func verificationEdit(r toolExecResult) bool {
	if r.state != ToolStateCompleted || r.err != nil || r.isErr {
		return false
	}
	name := canonicalToolName(r.tc.Name)
	if r.tool != nil {
		name = r.tool.Name()
	}
	switch name {
	case "Write", "Edit", "NotebookEdit", "MultiEdit", "Patch", "StructuredEdit", "PowerShell":
		return true
	case "StrReplaceEditor":
		return r.tc.Arguments["command"] != "view"
	case "Bash":
		return tool.ExploreBashAllowed(extractBashCommand(r.tc.Arguments)) != nil
	}
	return false
}

// verifyExhaustionSummary renders the cap-exceeded summary text: the
// graceful-exhaustion synthesis when REFLECT_GRACEFUL_EXHAUSTION=1 (same
// gate as emitExhaustion), else the verifyloop plain summary.
func (s *Session) verifyExhaustionSummary(ctx context.Context, cycle *verifyloop.Cycle) string {
	plain := ""
	if cycle != nil {
		plain = cycle.Summary()
	}
	if gracefulExhaustionEnabled() && cycle != nil && cycle.LastRound().Round > 0 {
		reason := "post-edit verification stopped"
		if cycle.StopReason() != "" {
			reason += ": " + cycle.StopReason()
		}
		if synth := s.SynthesisForExhaustion(ctx, reason); strings.TrimSpace(synth) != "" {
			// Keep the measured outcome visible even if the model omits it.
			return plain + "\n\n" + synth
		}
	}
	return plain
}
