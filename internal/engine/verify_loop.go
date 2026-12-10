package engine

import (
	"context"
	"strings"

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
		cfg := s.VerifyLoopConfig()
		dir := s.configuredWorkingDir()
		if dir == "" {
			dir = s.WorkingDir()
		}
		checks, err := verifyloop.DiscoverChecks(dir, cfg)
		if err != nil || len(checks) == 0 {
			// Discovery failure or nothing to run is not a green check to
			// hide behind: report no-checks so the turn finishes normally
			// (the pre-existing `reflect verify` path reports discovery
			// problems explicitly instead of silently passing here).
			c := verifyloop.NewCycle(cfg, nil, s.verifyExec)
			*cycle = c
			return c.Observe(ctx, dir), verifyloop.RoundResult{}
		}
		*cycle = verifyloop.NewCycle(cfg, checks, s.verifyExec)
	}
	dir := s.configuredWorkingDir()
	if dir == "" {
		dir = s.WorkingDir()
	}
	outcome := (*cycle).Observe(ctx, dir)
	return outcome, (*cycle).LastRound()
}

// verifyExhaustionSummary renders the cap-exceeded summary text: the
// graceful-exhaustion synthesis when REFLECT_GRACEFUL_EXHAUSTION=1 (same
// gate as emitExhaustion), else the verifyloop plain summary.
func (s *Session) verifyExhaustionSummary(ctx context.Context, cycle *verifyloop.Cycle) string {
	plain := ""
	if cycle != nil {
		plain = cycle.Summary()
	}
	if gracefulExhaustionEnabled() {
		reason := "post-edit verification stopped"
		if cycle != nil && cycle.StopReason() != "" {
			reason += ": " + cycle.StopReason()
		}
		if synth := s.SynthesisForExhaustion(ctx, reason); strings.TrimSpace(synth) != "" {
			return synth
		}
	}
	return plain
}
