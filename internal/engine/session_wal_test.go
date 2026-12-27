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

// Killing the host while it waits for the next model request must not leave
// a completed write looking like an outstanding call.
func TestKeepWALPersistsResultBeforeNextRequest(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	s := NewSession("test", "model", "system", tool.NewRegistry())
	s.KeepWAL("write")
	defer s.Persistence().WAL().Close()
	s.AddUser("create the file")
	s.Persistence().AppendAssistantJournaled(types.RelayMessage{
		Role:    "assistant",
		ToolUse: []types.ToolCall{{ID: "first", Name: "Write"}},
	})
	s.Persistence().AppendUserJournaled(types.RelayMessage{
		Role:        "user",
		ToolResults: []types.ToolResult{{ToolUseID: "first", Content: "wrote the file"}},
	})

	// Read the disk directly, without closing, saving, flushing or waiting.
	recovered, err := session.RecoverFromWAL("write")
	if err != nil || recovered == nil {
		t.Fatalf("could not read the journal: %v", err)
	}
	if len(recovered.Messages) != 3 || len(recovered.Messages[2].ToolResults) != 1 ||
		recovered.Messages[2].ToolResults[0].ToolUseID != "first" {
		t.Fatalf("missing result after completed tool call: %+v", recovered.Messages)
	}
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

func TestKeepWALClosesOnlyUnansweredCallsBeforeFollowup(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	s := NewSession("test", "model", "system", tool.NewRegistry())
	history := []types.RelayMessage{
		{Role: "assistant", ToolUse: []types.ToolCall{{ID: "a", Name: "Read"}}},
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "a", Content: "prior"}}},
		{Role: "user", Content: "work"},
		{Role: "assistant", ToolUse: []types.ToolCall{{ID: "a", Name: "Write"}, {ID: "b", Name: "Bash"}}},
		{Role: "user", ToolResults: []types.ToolResult{{ToolUseID: "a", Content: "wrote"}}},
	}
	// The previous save contains a system header and context. Only the
	// first two transcript messages are in it. The rest came from the WAL.
	if err := s.RestoreConversation(history[:2], nil); err != nil {
		t.Fatal(err)
	}
	s.AppendSystemContext("repository notes")
	if err := s.RestoreConversation(history, s.JournalWire()); err != nil {
		t.Fatal(err)
	}
	if s.MessageCount() != len(history) {
		t.Fatal("loading the session changed its history")
	}
	s.KeepWAL("recovered")
	defer s.Persistence().WAL().Close()
	s.AddUser("check the file first")
	s.AddUser("more instructions")
	logged, err := session.RecoverFromWAL("recovered")
	if err != nil || logged == nil || len(logged.Messages) != 3 {
		t.Fatalf("unexpected journal: %+v, %v", logged, err)
	}
	results := logged.Messages[0].ToolResults
	if len(results) != 1 || !results[0].IsError || results[0].ToolUseID != "b" || !strings.Contains(results[0].Content, "unknown") {
		t.Fatalf("got %+v, want only an uncertain result for the Bash call", results)
	}
	if got := s.RawMessages(); got[4].ToolResults[0].Content != "wrote" || got[6].Content != "check the file first" || len(got) != 8 {
		t.Fatalf("unexpected transcript: %+v", got)
	}
	if err := s.Persistence().Reconstructible(); err != nil {
		t.Fatal(err)
	}
}
