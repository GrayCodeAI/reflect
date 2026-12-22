package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/types"
)

// Files of one package share their first line. Reading several in one step must
// give the model each of them, under the ID of the call that asked for it:
// providers refuse a conversation with any other ID.
func TestManageContextKeepsTheResultOfEveryParallelCall(t *testing.T) {
	outputs := map[string]string{
		"a": "package engine\n\nfunc A() {}\n",
		"b": "package engine\n\nfunc B() {}\n",
		"c": "package engine\n\nfunc C() {}\n",
		"d": "package engine\n\nfunc D() {}\n",
	}
	checkParallelResults(t, outputs, false)
}

func TestManageContextKeepsTheErrorOfEveryParallelCall(t *testing.T) {
	refused := "permission denied: " + strings.Repeat("the user did not allow this command. ", 5)
	checkParallelResults(t, map[string]string{"a": refused, "b": refused, "c": refused}, true)
}

func checkParallelResults(t *testing.T, outputs map[string]string, isError bool) {
	t.Helper()
	call := types.RelayMessage{Role: "assistant", Content: " "}
	var results []types.RelayMessage
	for _, id := range []string{"a", "b", "c", "d"} {
		output, ok := outputs[id]
		if !ok {
			continue
		}
		call.ToolUse = append(call.ToolUse, types.ToolCall{ID: id, Name: "Read", Arguments: map[string]any{"path": id + ".go"}})
		results = append(results, types.RelayMessage{
			Role: "user", Content: output,
			ToolResults: []types.ToolResult{{ToolUseID: id, Content: output, IsError: isError}},
		})
	}
	s := testSession(t, 128000)
	s.Persistence().SetRawMessages(append([]types.RelayMessage{{Role: "user", Content: "read them"}, call}, results...))

	s.ManageContextBeforeTurn(context.Background())

	answered := map[string]string{}
	for _, msg := range s.RawMessages() {
		for _, tr := range msg.ToolResults {
			if _, ok := outputs[tr.ToolUseID]; !ok {
				t.Errorf("result for call %q, which nobody made", tr.ToolUseID)
			}
			if tr.IsError != isError {
				t.Errorf("result %s: error = %v, want %v", tr.ToolUseID, tr.IsError, isError)
			}
			answered[tr.ToolUseID] = tr.Content
		}
	}
	for id, output := range outputs {
		got, ok := answered[id]
		if !ok {
			t.Errorf("call %s lost its result", id)
		} else if got != output && !strings.Contains(got, "same") {
			t.Errorf("result of call %s = %q, want %q", id, got, output)
		}
	}
}
