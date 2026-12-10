package streaming

import "testing"

// G09 typed-lane tests: steer splices between tool batches, followUp is
// held for run end, and legacy zero-mode messages keep steering meaning.

func TestSteeringQueue_DrainSteerLeavesFollowUp(t *testing.T) {
	t.Parallel()
	sq := NewSteeringQueue()
	sq.EnqueueMode(QueueFollowUp, "after this run")
	sq.EnqueueMode(QueueSteer, "mid-run guidance")
	sq.Enqueue(SteeringMessage{Content: "legacy guidance"}) // zero mode = steer

	steered := sq.DrainSteer()
	if len(steered) != 2 || steered[0].Content != "mid-run guidance" || steered[1].Content != "legacy guidance" {
		t.Fatalf("DrainSteer = %+v", steered)
	}
	// Follow-up survives the between-batches drain untouched.
	if !sq.HasPending() || sq.HasSteering() {
		t.Fatal("follow-up must remain queued, with nothing left to steer")
	}
	followUps := sq.DrainFollowUp()
	if len(followUps) != 1 || followUps[0].Content != "after this run" {
		t.Fatalf("DrainFollowUp = %+v", followUps)
	}
	if sq.HasPending() {
		t.Fatal("queue must be empty after both drains")
	}
}

func TestSteeringQueue_DrainModePriorityPreserved(t *testing.T) {
	t.Parallel()
	sq := NewSteeringQueue()
	sq.Enqueue(SteeringMessage{Content: "normal steer"})
	sq.Enqueue(SteeringMessage{Content: "urgent steer", Priority: 1})

	steered := sq.DrainSteer()
	if len(steered) != 2 || steered[0].Content != "urgent steer" {
		t.Fatalf("priority order lost: %+v", steered)
	}
}

func TestSteeringQueue_DrainAllStillLegacy(t *testing.T) {
	t.Parallel()
	sq := NewSteeringQueue()
	sq.EnqueueMode(QueueSteer, "s")
	sq.EnqueueMode(QueueFollowUp, "f")

	// Drain() is the legacy escape hatch: everything, in order.
	all := sq.Drain()
	if len(all) != 2 || all[0].Content != "s" || all[1].Content != "f" {
		t.Fatalf("Drain = %+v", all)
	}
}
