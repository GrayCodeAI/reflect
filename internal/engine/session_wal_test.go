package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// partialLS fails for the path "missing".
type partialLS struct{}

func (partialLS) Name() string               { return "LS" }
func (partialLS) Description() string        { return "test tool" }
func (partialLS) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (partialLS) Execute(_ context.Context, input json.RawMessage) (string, error) {
	if strings.Contains(string(input), "missing") {
		return "partial diagnostics", errors.New("check failed")
	}
	return "app.go", nil
}

// Until a save, the WAL has every message of a turn once and in order, with the
// calls, the results and which of them failed.
func TestKeepWALHoldsTheTurn(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	call := func(id, path string) *types.ToolCall {
		return &types.ToolCall{ID: id, Name: "LS", Arguments: map[string]any{"path": path}}
	}
	s := NewSession("test", "model", "system", tool.NewRegistry(partialLS{}))
	s.SetTestClient(&turnsClient{turns: [][]types.RelayStreamEvent{
		{{Type: "content", Content: "First I look."}, {Type: "tool_call", ToolCall: call("a", "missing")}, {Type: "tool_call", ToolCall: call("b", ".")}, {Type: "done", StopReason: "tool_use"}},
		answer("One is missing.", "end_turn"),
	}})
	s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	s.KeepWAL("turn")
	s.AddUser("look around")
	lastDone(t, s)
	if err := s.Persistence().WAL().Flush(); err != nil {
		t.Fatal(err)
	}
	logged, err := session.RecoverFromWAL("turn")
	if err != nil || logged == nil {
		t.Fatalf("no log: %v", err)
	}
	turn := session.FromRuntimeMessages(s.RawMessages())
	got, _ := json.Marshal(logged.Messages)
	want, _ := json.Marshal(turn)
	if string(got) != string(want) {
		t.Errorf("logged %s\nwant %s", got, want)
	}
	if len(turn) != 5 || len(turn[1].ToolUse) != 2 || !turn[2].ToolResults[0].IsError || turn[3].ToolResults[0].IsError {
		t.Errorf("unexpected turn: %s", want)
	}
}
