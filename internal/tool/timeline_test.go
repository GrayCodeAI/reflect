package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTimelineStore_HierarchyProgressAndCycleValidation(t *testing.T) {
	store := NewTimelineStore()
	ctx := WithToolContext(context.Background(), &ToolContext{
		Timeline: func() *TimelineStore { return store },
	})
	ed := TimelineTool{}

	startIn, _ := json.Marshal(map[string]any{"action": "start_tree", "title": "Ship release"})
	out, err := ed.Execute(ctx, startIn)
	if err != nil || !strings.Contains(out, "tree-1") {
		t.Fatalf("start_tree failed: err=%v out=%q", err, out)
	}

	// Create root parent + 2 weighted leaves.
	patchIn, _ := json.Marshal(map[string]any{
		"action": "patch_tasks",
		"patches": []map[string]any{
			{"id": "root", "title": "Release work", "status": "active"},
			{"id": "tests", "parent": "root", "title": "Run tests", "status": "done", "time_share": 3},
			{"id": "docs", "parent": "root", "title": "Update docs", "status": "pending", "time_share": 1},
		},
	})
	out, err = ed.Execute(ctx, patchIn)
	if err != nil {
		t.Fatalf("patch_tasks failed: %v", err)
	}
	var snap TimelineSnapshot
	if err := json.Unmarshal([]byte(out), &snap); err != nil {
		t.Fatal(err)
	}
	// Weighted leaf rollup: 3 / (3+1) = 0.75 done share!
	if snap.Trees[0].Summary.Progress != 0.75 {
		t.Fatalf("Summary.Progress = %v, want 0.75", snap.Trees[0].Summary.Progress)
	}

	// Reject edits missing required note.
	badNoteIn, _ := json.Marshal(map[string]any{
		"action": "patch_tasks",
		"patches": []map[string]any{
			{"id": "docs", "status": "active"},
		},
	})
	if _, err := ed.Execute(ctx, badNoteIn); err == nil || !strings.Contains(err.Error(), "note") {
		t.Fatalf("expected note error, got %v", err)
	}

	// Reject cyclic parent graph.
	cycleIn, _ := json.Marshal(map[string]any{
		"action": "patch_tasks",
		"patches": []map[string]any{
			{"id": "root", "parent": "docs", "note": "cycle attempt"},
		},
	})
	if _, err := ed.Execute(ctx, cycleIn); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got %v", err)
	}

	// Reject oversized patch batches to prevent allocation overflow.
	huge := make([]TimelineTaskPatch, maxTimelinePatchBatch+1)
	if _, err := store.PatchTasks("", huge); err == nil || !strings.Contains(err.Error(), "too many patches") {
		t.Fatalf("expected oversized batch rejection, got %v", err)
	}
}
