package engine

import "fmt"

// StopReason says why a turn ended. It travels on the "done" StreamEvent.
type StopReason string

// The reasons a turn ends. Everything but StopEndTurn left the request
// unfinished, even though the turn ended without an "error" event.
const (
	StopEndTurn      StopReason = "end_turn"
	StopMaxTokens    StopReason = "max_tokens"    // the answer was cut off
	StopTurnLimit    StopReason = "turn_limit"    // the configured number of model turns
	StopUsageLimit   StopReason = "usage_limit"   // tokens, tool calls, spend or quota
	StopLoop         StopReason = "loop"          // repetition without progress
	StopChecksFailed StopReason = "checks_failed" // post-edit checks still fail
	StopTimeout      StopReason = "timeout"
	StopCancelled    StopReason = "cancelled"
)

// IncompleteError reports a turn that ended before the request was finished.
type IncompleteError struct{ Reason StopReason }

func (e *IncompleteError) Error() string {
	what := string(e.Reason)
	switch e.Reason {
	case StopMaxTokens:
		what = "the model's answer was cut off at its output limit"
	case StopTurnLimit:
		what = "turn limit reached"
	case StopUsageLimit:
		what = "usage limit reached"
	case StopLoop:
		what = "stopped after repeating without progress"
	case StopChecksFailed:
		what = "checks still fail after the edits"
	case StopTimeout:
		what = "time budget exhausted"
	case StopCancelled:
		what = "cancelled"
	}
	return fmt.Sprintf("incomplete: %s", what)
}

// Incomplete returns an *IncompleteError when ev ends a turn that did not
// finish the request, and nil for every other event. Callers that report
// success or act on the result must check it: such a turn has no "error" event.
func (ev StreamEvent) Incomplete() error {
	if ev.Type != "done" || ev.StopReason == "" || ev.StopReason == StopEndTurn {
		return nil
	}
	return &IncompleteError{Reason: ev.StopReason}
}

// finalStopReason maps the provider's stop reason for a turn's last answer.
func finalStopReason(provider string) StopReason {
	switch provider {
	case "max_tokens", "length":
		return StopMaxTokens
	default:
		return StopEndTurn
	}
}
