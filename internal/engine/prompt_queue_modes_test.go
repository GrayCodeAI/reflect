package engine

import (
	"testing"
	"time"
)

// G09 typed queue-mode tests: steer is delivered after the current tool
// batch, followUp only after the run ends, enqueue is a plain turn.

func TestPromptQueue_ModeLanes(t *testing.T) {
	pq := NewPromptQueue()
	pq.EnqueueMode(QueueFollowUp, "after run", "user")
	time.Sleep(time.Millisecond)
	pq.EnqueueMode(QueueSteer, "mid run", "user")
	time.Sleep(time.Millisecond)
	pq.EnqueueMode(QueueEnqueue, "next turn", "user")

	steer, ok := pq.DequeueMode(QueueSteer)
	if !ok || steer.Text != "mid run" {
		t.Fatalf("DequeueMode(steer) = %+v, %v", steer, ok)
	}
	if pq.Len() != 2 {
		t.Fatalf("len = %d after steer dequeue, want 2", pq.Len())
	}
	follow, ok := pq.DequeueMode(QueueFollowUp)
	if !ok || follow.Text != "after run" {
		t.Fatalf("DequeueMode(followUp) = %+v, %v", follow, ok)
	}
	next, ok := pq.DequeueMode(QueueEnqueue)
	if !ok || next.Text != "next turn" {
		t.Fatalf("DequeueMode(enqueue) = %+v, %v", next, ok)
	}
	if _, ok := pq.DequeueMode(QueueSteer); ok {
		t.Fatal("empty queue must not dequeue")
	}
}

func TestPromptQueue_DrainModeLeavesOtherLanes(t *testing.T) {
	pq := NewPromptQueue()
	pq.EnqueueMode(QueueFollowUp, "f1", "user")
	pq.EnqueueMode(QueueEnqueue, "e1", "user")
	pq.EnqueueMode(QueueFollowUp, "f2", "user")

	got := pq.DrainMode(QueueFollowUp)
	if len(got) != 2 || got[0].Text != "f1" || got[1].Text != "f2" {
		t.Fatalf("DrainMode(followUp) = %+v", got)
	}
	rest, ok := pq.Dequeue()
	if !ok || rest.Text != "e1" {
		t.Fatalf("remaining = %+v, %v", rest, ok)
	}
}

// Typed items must never be merged into a plain combined turn: a
// follow-up merged into the current prompt would be delivered mid-run.
func TestPromptQueue_CombineSkipsTypedModes(t *testing.T) {
	pq := NewPromptQueue()
	pq.EnqueueMode(QueueEnqueue, "plain one", "user")
	pq.EnqueueMode(QueueFollowUp, "later please", "user")
	pq.EnqueueMode(QueueEnqueue, "plain two", "user")

	merged, ids, combined := pq.DequeueCombined()
	if combined {
		t.Fatalf("plain front must not absorb typed follower: %+v %v", merged, ids)
	}
	if merged.Text != "plain one" || len(ids) != 1 {
		t.Fatalf("front = %+v ids %v", merged, ids)
	}
	front, ok := pq.DequeueMode(QueueFollowUp)
	if !ok || front.Text != "later please" {
		t.Fatalf("followUp = %+v, %v", front, ok)
	}
}

// Session-level contract: Steer lands on the between-batches lane,
// FollowUp is held until DrainFollowUps at run end, exactly once.
func TestSessionTypedQueueLanes(t *testing.T) {
	s := testSession(t, 128000)

	s.Steer("focus on auth")
	s.FollowUp("also run the linter")
	s.FollowUp("and summarize")

	sq := s.Persistence().Steering()
	if !sq.HasSteering() {
		t.Fatal("steer must be pending on the steering lane")
	}
	// Between tool batches the loop drains steer only.
	steered := sq.DrainSteer()
	if len(steered) != 1 || steered[0].Content != "focus on auth" {
		t.Fatalf("steered = %+v", steered)
	}
	// Follow-ups survive mid-run drains and arrive once, FIFO, at run end.
	got := s.DrainFollowUps()
	if len(got) != 2 || got[0] != "also run the linter" || got[1] != "and summarize" {
		t.Fatalf("DrainFollowUps = %v", got)
	}
	if again := s.DrainFollowUps(); len(again) != 0 {
		t.Fatalf("follow-ups must deliver exactly once, got %v again", again)
	}
	if s.EnqueuePrompt("plain next") == "" {
		t.Fatal("EnqueuePrompt must return an id")
	}
	if _, ok := s.PromptQueue().DequeueMode(QueueEnqueue); !ok {
		t.Fatal("enqueue lane must hold the plain prompt")
	}
}

func TestQueueModesEnabledGate(t *testing.T) {
	t.Setenv("REFLECT_QUEUE_MODES", "")
	if !QueueModesEnabled() {
		t.Fatal("unset must enable typed modes")
	}
	t.Setenv("REFLECT_QUEUE_MODES", "0")
	if QueueModesEnabled() {
		t.Fatal("REFLECT_QUEUE_MODES=0 must disable typed modes")
	}
	t.Setenv("REFLECT_QUEUE_MODES", "1")
	if !QueueModesEnabled() {
		t.Fatal("REFLECT_QUEUE_MODES=1 must enable typed modes")
	}
}
