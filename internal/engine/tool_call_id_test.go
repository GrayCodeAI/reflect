package engine

import (
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// Some models leave tool call ids out or number them from zero in each answer.
// Hosts and providers match a result to its call by the id.
func TestToolCallsHaveUniqueIDs(t *testing.T) {
	calls := func(ids ...string) (events []types.RelayStreamEvent) {
		for _, id := range ids {
			events = append(events, types.RelayStreamEvent{Type: "tool_call", ToolCall: &types.ToolCall{ID: id, Name: "Noop"}})
		}
		return append(events, types.RelayStreamEvent{Type: "done", StopReason: "tool_use"})
	}
	inText := answer(`<tool_call>{"name":"Noop","arguments":{}}</tool_call>`, "stop")
	for name, tc := range map[string]struct {
		first, second []types.RelayStreamEvent
		want          int
	}{
		"no ids":            {calls("", ""), calls(""), 3},
		"ids from zero":     {calls("call_0", "call_1"), calls("call_0"), 3},
		"calls in the text": {inText, inText, 2},
	} {
		t.Run(name, func(t *testing.T) {
			client := &turnsClient{turns: [][]types.RelayStreamEvent{tc.first, tc.second, answer("finished", "stop")}}
			s := NewSessionWithClient(client, "test", "test-model", "", tool.NewRegistry(noopTool{}), false)
			s.evalStateDir = t.TempDir()
			s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
			s.AddUser("call the tool twice, please")
			ch, err := s.Stream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			started, finished := map[string]int{}, map[string]int{}
			for ev := range ch {
				switch ev.Type {
				case "tool_use":
					started[ev.ToolID]++
				case "tool_result":
					finished[ev.ToolID]++
				}
			}
			called, answered := map[string]int{}, map[string]int{}
			for _, msg := range s.RawMessages() {
				for _, call := range msg.ToolUse {
					called[call.ID]++
				}
				for _, result := range msg.ToolResults {
					answered[result.ToolUseID]++
				}
			}
			for where, ids := range map[string]map[string]int{
				"tool_use events": started, "tool_result events": finished, "calls in the transcript": called, "results in the transcript": answered,
			} {
				if len(ids) != tc.want || ids[""] > 0 {
					t.Errorf("%s = %v, want %d different ids", where, ids, tc.want)
				}
			}
		})
	}
}
