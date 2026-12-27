package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/control"

	"github.com/GrayCodeAI/reflect/internal/engine/branching"
)

// gracefulExhaustionEnv opts the guard path into exhaustion synthesis. Off by
// default: synthesis is a blocking provider call and the default loop must
// stop immediately when limits are hit.
const gracefulExhaustionEnv = "REFLECT_GRACEFUL_EXHAUSTION"

// interruption says why ctx, which is done, ended the turn.
func interruption(ctx context.Context) (message string, reason StopReason) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "Time budget exhausted.", StopTimeout
	}
	return "Request cancelled.", StopCancelled
}

// checkGuardConditions runs all pre-turn guard checks.
// Returns false when the loop should stop (abort conditions met).
// On first-stage loop detection, injects a break-loop message and continues.
func (s *Session) checkGuardConditions(ctx context.Context, ch chan<- StreamEvent, turnCount int, snowball *branching.SnowballDetector, loopDet *control.LoopDetector) bool {
	if ctx.Err() != nil {
		msg, reason := interruption(ctx)
		ch <- StreamEvent{Type: "content", Content: "\n\n" + msg}
		ch <- StreamEvent{Type: "done", StopReason: reason}
		return false
	}

	if snowball.ShouldAbort() {
		ch <- StreamEvent{Type: "content", Content: "\n\nStopped: " + snowball.StopReason() + " Send a follow-up to continue from this conversation."}
		ch <- StreamEvent{Type: "done", StopReason: StopLoop}
		return false
	}

	if loopDet.IsDoomLoop() {
		ch <- StreamEvent{Type: "content", Content: "\n\n" + "STOP:" + " " + loopDet.DoomLoopWarning()}
		ch <- StreamEvent{Type: "done", StopReason: StopLoop}
		return false
	}
	if loopDet.IsLooping() && !loopDet.Escalated() {
		loopDet.MarkEscalated()
		s.AddAssistant(loopDet.LoopWarning())
		s.AddUser("You are stuck in a loop. Try a completely different approach. If you cannot make progress, explain what's blocking you.")
	}

	if s.LifecycleSvc().Limits() != nil {
		if exceeded, reason := s.LifecycleSvc().Limits().IsExceeded(); exceeded {
			s.emitExhaustion(ctx, ch, reason)
			return false
		}
	}
	if allowed, reason := s.usageCanProceed(); !allowed {
		s.emitExhaustion(ctx, ch, reason)
		return false
	}

	if s.LifecycleSvc() != nil && s.LifecycleSvc().Limits().MaxTurns() > 0 && turnCount >= s.LifecycleSvc().Limits().MaxTurns() {
		s.emitExhaustion(ctx, ch, "turn limit reached")
		return false
	}

	// P1-11 UsageLimits (hard per-run ceilings): checked per step before a
	// new LLM call is issued. Covers trips recorded at iteration end
	// (steps/tool calls) and wall-clock expiry between steps; request/
	// token/cost trips are surfaced immediately in stream.go. No-op when
	// no hard UsageLimits are configured.
	if ub := s.usageBudgetIfSet(); ub != nil {
		if err := ub.Check(); err != nil {
			s.emitUsageLimitExceeded(ch, err)
			return false
		}
	}

	return true
}

// emitExhaustion stops the loop with a graceful completion: one final
// tools-disabled LLM call synthesizes a summary of the work (herm's graceful
// exhaustion). Falls back to a static "limit reached" message when synthesis is
// unavailable or fails.
//
// Synthesis performs a blocking provider call, so it is opt-in via
// REFLECT_GRACEFUL_EXHAUSTION=1: the guard path must stay fast and non-blocking
// by default (a stalled guard delays every terminal event downstream).
func (s *Session) emitExhaustion(ctx context.Context, ch chan<- StreamEvent, reason string) {
	stop := StopUsageLimit
	if strings.HasPrefix(reason, "turn limit") {
		stop = StopTurnLimit
	}
	if gracefulExhaustionEnabled() {
		if synth := s.SynthesisForExhaustion(ctx, reason); synth != "" {
			ch <- StreamEvent{Type: "content", Content: "\n\n" + synth}
			ch <- StreamEvent{Type: "done", StopReason: stop}
			return
		}
	}
	message := fmt.Sprintf("\n\nLimit reached: %s", reason)
	for _, prefix := range []string{"tool call limit", "file write limit", "bash command limit", "turn limit", "output token limit"} {
		if strings.HasPrefix(reason, prefix) {
			message += ". Send a follow-up to continue; this limit resets with each new request."
			break
		}
	}
	ch <- StreamEvent{Type: "content", Content: message}
	ch <- StreamEvent{Type: "done", StopReason: stop}
}

// gracefulExhaustionEnabled reports whether opt-in exhaustion synthesis is on.
func gracefulExhaustionEnabled() bool {
	switch os.Getenv(gracefulExhaustionEnv) {
	case "1", "true", "TRUE", "True":
		return true
	default:
		return false
	}
}
