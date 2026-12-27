package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/snapshot"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

type overwriteTool struct{ path, content string }

func (overwriteTool) Name() string               { return "Write" }
func (overwriteTool) Description() string        { return "test tool" }
func (overwriteTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (o overwriteTool) Execute(context.Context, json.RawMessage) (string, error) {
	return "ok", os.WriteFile(o.path, []byte(o.content), 0o600)
}

// What the agent changes first may be work that is not committed yet. Without a
// snapshot from before, no snapshot can bring it back.
func TestFirstChangeOfARunCanBeUndone(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	const mine = "package main // not committed yet\n"
	if err := os.WriteFile(path, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshots := snapshot.New(dir)
	if err := snapshots.Init(); err != nil {
		t.Fatal(err)
	}
	client := &turnsClient{turns: [][]types.RelayStreamEvent{
		{{Type: "tool_call", ToolCall: &types.ToolCall{ID: "a", Name: "Write", Arguments: map[string]any{"file_path": path}}}, {Type: "done", StopReason: "tool_use"}},
		answer("Done.", "end_turn"),
	}}
	s := NewSessionWithClient(client, "test", "test-model", "", tool.NewRegistry(overwriteTool{path, "package main\n"}), false)
	s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	s.SetSnapshots(snapshots)
	s.AddUser("Rewrite main.go")
	lastDone(t, s)
	if got, _ := os.ReadFile(path); string(got) == mine {
		t.Fatal("the agent did not change the file")
	}

	// The snapshot of the change is made in the background.
	var history []snapshot.Patch
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		var err error
		if history, err = snapshots.History(10); err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(history, func(p snapshot.Patch) bool { return p.Message == "Write" }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no snapshot of the change: %+v", history)
		}
	}
	if err := snapshots.Restore(history[len(history)-1].Hash); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != mine {
		t.Errorf("the oldest snapshot has %q, want %q", got, mine)
	}
}
