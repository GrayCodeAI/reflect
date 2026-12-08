package tool

import (
	"slices"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

func TestTeamBoardReplaysRevisionsAfterDeletesResetAndOutOfOrderPublication(t *testing.T) {
	log := eventlog.New(nil)
	board, err := SessionTaskBoard(log)
	if err != nil {
		t.Fatal(err)
	}
	first := board.Create("First", "details", "", map[string]any{"work": map[string]any{"items": []any{"one"}}})
	first.Metadata["work"].(map[string]any)["items"].([]any)[0] = "changed outside"
	task, ok := board.Get(first.ID)
	if !ok || task.Metadata["work"].(map[string]any)["items"].([]any)[0] != "one" {
		t.Fatal("caller changed the shared record")
	}
	board.Update(first.ID, func(t *Task) { t.Status = TaskStatusCompleted })
	board.CompactCompleted()
	board.Create("before reset", "details", "", nil)
	board.Reset()
	last := board.Create("After reset", "details", "", nil)
	deleted := board.Create("removed", "details", "", nil)
	board.Delete(deleted.ID)
	wire, err := eventlog.MarshalWire(log.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	events, err := eventlog.DecodeWire(wire)
	if err != nil {
		t.Fatal(err)
	}
	// Listener notifications may be published in a different order from mutation.
	slices.Reverse(events)
	visible, err := ProjectTeamTasks(events)
	if err != nil || len(visible) != 1 || visible[0].ID != last.ID || visible[0].Subject != "After reset" {
		t.Fatalf("replay mismatch: %+v, %v", visible, err)
	}
}
