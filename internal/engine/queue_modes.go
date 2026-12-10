package engine

import (
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/streaming"
)

// Typed in-process input queue contracts (G09).
//
//   - Steer: guidance for the *current* run. Spliced into the transcript
//     after the current tool batch, before the next model step (the drain
//     point in stream.go). Hosts: TUI, daemon POST .../steer.
//   - FollowUp: a message for *after* the current run. It is never spliced
//     mid-run; the host drains it at run end (DrainFollowUps) and submits
//     it as the next user turn.
//   - Enqueue: a plain next-turn prompt on PromptQueue (legacy behaviour).
//
// Ordering contract: within one mode, FIFO. Across modes, steer beats
// followUp mid-run by construction (only steer is drained between tool
// batches); at run end the host chooses the order via DrainFollowUps /
// PromptQueue.DrainMode.

// Steer queues content for splicing after the current tool batch.
// Safe on a nil session or missing steering queue (no-op).
func (s *Session) Steer(content string) {
	if s == nil {
		return
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return
	}
	if sq := s.Persistence().Steering(); sq != nil {
		sq.EnqueueMode(QueueSteer, content)
	}
}

// FollowUp queues content for delivery after the current run ends. It is
// recorded on both queues' typed lanes: the SteeringQueue lane keeps
// mid-run hosts honest via DrainSteer (which skips it), and PromptQueue
// holds it for run-end hosts. Safe on a nil session.
func (s *Session) FollowUp(content string) string {
	if s == nil {
		return ""
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if sq := s.Persistence().Steering(); sq != nil {
		sq.EnqueueMode(QueueFollowUp, content)
	}
	if pq := s.PromptQueue(); pq != nil {
		return pq.EnqueueMode(QueueFollowUp, content, "user")
	}
	return ""
}

// EnqueuePrompt queues a plain next-turn prompt on PromptQueue (G09
// enqueue lane). It returns the prompt id, or "" on a nil session.
func (s *Session) EnqueuePrompt(content string) string {
	if s == nil {
		return ""
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if pq := s.PromptQueue(); pq != nil {
		return pq.EnqueueMode(QueueEnqueue, content, "user")
	}
	return ""
}

// DrainFollowUps removes and returns every follow-up queued for delivery
// after the current run, in FIFO order. Hosts call this at run end and
// submit the results as successive user turns. Both lanes are drained so
// a follow-up recorded by FollowUp is delivered exactly once (the
// PromptQueue copy is authoritative when present).
func (s *Session) DrainFollowUps() []string {
	if s == nil {
		return nil
	}
	var out []string
	if pq := s.PromptQueue(); pq != nil {
		for _, p := range pq.DrainMode(QueueFollowUp) {
			out = append(out, p.Text)
		}
	}
	if sq := s.Persistence().Steering(); sq != nil {
		// Drop the steering-lane copies so DrainSteer semantics stay
		// unambiguous; only surface them when PromptQueue had none.
		steeringLane := sq.DrainFollowUp()
		if out == nil {
			for _, m := range steeringLane {
				out = append(out, m.Content)
			}
		}
	}
	return out
}

// Compile-time lane checks: the typed constructors live on the streaming
// queue and are re-exported through the engine aliases in prompt_queue.go.
var (
	_ = streaming.SteerMessage
	_ = streaming.FollowUpMessage
)
