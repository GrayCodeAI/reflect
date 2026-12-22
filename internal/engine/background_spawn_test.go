package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	agentcontracts "github.com/GrayCodeAI/reflect/internal/contracts/agent"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// replyClient answers each model call from the transcript it receives.
type replyClient func(messages []types.RelayMessage) []types.RelayStreamEvent

func (c replyClient) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	return nil, errors.New("not scripted")
}

func (c replyClient) StreamChatContinue(_ context.Context, messages []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	events := c(messages)
	ch := make(chan types.RelayStreamEvent, len(events))
	for _, ev := range events {
		ch <- ev
	}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func (c replyClient) ManagesResilience() bool { return true }

func callTool(id, name string, args map[string]any) []types.RelayStreamEvent {
	return []types.RelayStreamEvent{
		{Type: "tool_call", ToolCall: &types.ToolCall{ID: id, Name: name, Arguments: args}},
		{Type: "done", StopReason: "tool_use"},
	}
}

// The Agent call returns at once. The sub-agent it started must go on working
// until the model reads its answer, and stop when the run ends.
func TestBackgroundSubAgentLivesAsLongAsTheRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"Agent", map[string]any{"prompt": "find the bug", "run_in_background": true}},
		{"MultiAgent", map[string]any{"tasks": []any{"find the bug"}, "run_in_background": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSession("", "mock-model", "test", tool.NewRegistry(tool.AgentTool{}, tool.MultiAgentTool{}, tool.WaitTasksTool{}))
			s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
			release, stopped := make(chan struct{}), make(chan struct{})
			s.Tools().SetAgentSpawnFn(func(ctx context.Context, _ agentcontracts.SpawnRequest) (agentcontracts.SpawnResult, error) {
				go func() {
					<-ctx.Done()
					close(stopped)
				}()
				select {
				case <-ctx.Done():
					return agentcontracts.SpawnResult{}, ctx.Err()
				case <-release:
					return agentcontracts.SpawnResult{Output: "the bug is in parser.go"}, nil
				}
			})
			var waited string
			turn := 0
			s.SetTestClient(replyClient(func(messages []types.RelayMessage) []types.RelayStreamEvent {
				last := messages[len(messages)-1]
				turn++
				switch turn {
				case 1:
					return callTool("a", tc.name, tc.args)
				case 2:
					time.AfterFunc(20*time.Millisecond, func() { close(release) })
					var reply struct {
						Agent  string
						Agents []string
					}
					if err := json.Unmarshal([]byte(last.ToolResults[0].Content), &reply); err != nil {
						t.Errorf("%s returned %q: %v", tc.name, last.ToolResults[0].Content, err)
					}
					ids := append(reply.Agents, reply.Agent)
					return callTool("b", "WaitTasks", map[string]any{"task_id": ids[0], "timeout_sec": 5})
				default:
					waited = last.ToolResults[0].Content
					return answer("The bug is in parser.go.", "end_turn")
				}
			}))
			s.AddUser("please find the bug in the background")
			lastDone(t, s)
			if !strings.Contains(waited, "the bug is in parser.go") {
				t.Errorf("the sub-agent stopped when the %s call returned: %q", tc.name, waited)
			}
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Error("the sub-agent may still work after the run ended")
			}
		})
	}
}
