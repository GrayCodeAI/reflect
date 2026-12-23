package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// turnsClient answers each model call with the next scripted turn, then
// repeats the last.
type turnsClient struct {
	turns  [][]types.RelayStreamEvent
	calls  int
	before func() // called before each answer
}

func (c *turnsClient) Chat(context.Context, []types.RelayMessage, types.ChatOptions) (*types.RelayResponse, error) {
	return nil, errors.New("not scripted")
}

func (c *turnsClient) StreamChatContinue(context.Context, []types.RelayMessage, types.ChatOptions, types.ContinuationConfig) (*types.StreamResult, error) {
	turn := c.turns[min(c.calls, len(c.turns)-1)]
	c.calls++
	if c.before != nil {
		c.before()
	}
	ch := make(chan types.RelayStreamEvent, len(turn))
	for _, ev := range turn {
		ch <- ev
	}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

func (c *turnsClient) ManagesResilience() bool { return true }

type noopTool struct{}

func (noopTool) Name() string                                             { return "Noop" }
func (noopTool) Description() string                                      { return "does nothing" }
func (noopTool) Parameters() map[string]interface{}                       { return map[string]interface{}{"type": "object"} }
func (noopTool) Execute(context.Context, json.RawMessage) (string, error) { return "ok", nil }

func answer(text, stop string) []types.RelayStreamEvent {
	return []types.RelayStreamEvent{{Type: "content", Content: text}, {Type: "done", StopReason: stop}}
}

func lastDone(t *testing.T, s *Session) StreamEvent {
	t.Helper()
	ch, err := s.Stream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var done StreamEvent
	for ev := range ch {
		if ev.Type == "error" {
			t.Fatalf("error event: %s", ev.Content)
		}
		if ev.Type == "done" {
			done = ev
		}
	}
	if done.Type == "" {
		t.Fatal("no done event")
	}
	return done
}

// A turn that ends without finishing the request must say so: hosts otherwise
// report it, commit it or build on it as a completed task.
func TestStreamReportsWhyTheTurnEnded(t *testing.T) {
	call := []types.RelayStreamEvent{
		{Type: "tool_call", ToolCall: &types.ToolCall{ID: "a", Name: "Noop", Arguments: map[string]any{}}},
		{Type: "done", StopReason: "tool_use"},
	}
	for _, tc := range []struct {
		name  string
		turns [][]types.RelayStreamEvent
		setup func(*Session)
		want  StopReason
	}{
		{"complete", [][]types.RelayStreamEvent{answer("all done", "end_turn")}, nil, StopEndTurn},
		{"complete, OpenAI wording", [][]types.RelayStreamEvent{answer("all done", "stop")}, nil, StopEndTurn},
		{"cut off", [][]types.RelayStreamEvent{answer("half an ans", "max_tokens")}, nil, StopMaxTokens},
		{"cut off, OpenAI wording", [][]types.RelayStreamEvent{answer("half an ans", "length")}, nil, StopMaxTokens},
		{"cut off, Responses API wording", [][]types.RelayStreamEvent{answer("half an ans", "max_output_tokens")}, nil, StopMaxTokens},
		{"context window full", [][]types.RelayStreamEvent{answer("half an ans", "model_context_window_exceeded")}, nil, StopMaxTokens},
		{"stopped by Relay for repeating itself", [][]types.RelayStreamEvent{answer("again and again and", "repeat")}, nil, StopLoop},
		{"declined", [][]types.RelayStreamEvent{answer("I can", "refusal")}, nil, StopRefusal},
		{"filtered", [][]types.RelayStreamEvent{answer("half an ans", "content_filter")}, nil, StopRefusal},
		{"filtered, Gemini wording", [][]types.RelayStreamEvent{answer("half an ans", "PROHIBITED_CONTENT")}, nil, StopRefusal},
		{"turn limit", [][]types.RelayStreamEvent{call}, func(s *Session) { setMaxTurns(s, 1) }, StopTurnLimit},
		{"spend", [][]types.RelayStreamEvent{call}, func(s *Session) {
			s.LifecycleSvc().Limits().SetMaxBudgetUSD(1)
			s.RestoreSpend(session.Spend{SpentUSD: 2})
		}, StopUsageLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSession("", "mock-model", "test", tool.NewRegistry(noopTool{}))
			s.SetTestClient(&turnsClient{turns: tc.turns})
			if tc.setup != nil {
				tc.setup(s)
			}
			s.AddUser("please refactor the parser module")
			done := lastDone(t, s)
			if done.StopReason != tc.want {
				t.Fatalf("stop reason = %q, want %q", done.StopReason, tc.want)
			}
			if err := done.Incomplete(); (err == nil) != (tc.want == StopEndTurn) {
				t.Fatalf("Incomplete() = %v", err)
			}
		})
	}
}

// stalledClient never finishes the answer, or never starts it.
type stalledClient struct {
	turnsClient
	starts bool
	says   string
}

func (c *stalledClient) StreamChatContinue(ctx context.Context, _ []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	if !c.starts {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ch := make(chan types.RelayStreamEvent, 1)
	ch <- types.RelayStreamEvent{Type: "content", Content: cmp.Or(c.says, "half an ans")}
	return &types.StreamResult{Events: ch}, nil
}

// A turn that is interrupted while the model works has to say so too: a host
// takes a stream that just closes for a finished request.
func TestStreamReportsAnInterruptedTurn(t *testing.T) {
	for _, starts := range []bool{true, false} {
		for range 10 { // the outcome used to be random
			s := NewSession("", "mock-model", "test", tool.NewRegistry(noopTool{}))
			s.SetTestClient(&stalledClient{starts: starts})
			s.AddUser("please refactor the parser module")
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			ch, err := s.Stream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var last StreamEvent
			for ev := range ch {
				last = ev
			}
			if last.Type != "done" || last.StopReason != StopTimeout {
				t.Fatalf("answer started = %v: the turn ended with %+v, want done for the reason %q", starts, last, StopTimeout)
			}
		}
	}
}

// The user has read what the model said before its answer broke off. The model
// and a resumed session have to know it too.
func TestAnUnfinishedAnswerStaysInTheConversation(t *testing.T) {
	const half = "The bug is in discount.go, line 12."
	stream := func(events ...types.RelayStreamEvent) *turnsClient {
		return &turnsClient{turns: [][]types.RelayStreamEvent{events}}
	}
	text := types.RelayStreamEvent{Type: "content", Content: half}
	done := types.RelayStreamEvent{Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: 120, CompletionTokens: 80}}
	costly := stream(text, done)
	for _, tc := range []struct {
		name   string
		client ChatClient
		setup  func(*Session)
	}{
		{"interrupted", &stalledClient{starts: true, says: half}, nil},
		{"the provider failed", stream(text, types.RelayStreamEvent{Type: "error", Error: "invalid request"}), nil},
		{"broke off in a tool call", stream(text, types.RelayStreamEvent{Type: "content", Content: "<tool_call>{"}, types.RelayStreamEvent{Type: "error", Error: "invalid request"}), nil},
		{"the budget is spent", costly, func(s *Session) {
			s.LifecycleSvc().Limits().SetMaxBudgetUSD(1)
			costly.before = func() { s.RestoreSpend(session.Spend{SpentUSD: 2}) }
		}},
		{"the token limit is reached", stream(text, done), func(s *Session) {
			if err := s.SetUsageLimits(UsageLimits{TokenBudget: 150}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSession("", "mock-model", "test", tool.NewRegistry(noopTool{}))
			s.SetTestClient(tc.client)
			if tc.setup != nil {
				tc.setup(s)
			}
			s.AddUser("please refactor the parser module")
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			ch, err := s.Stream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var shown string
			for ev := range ch {
				if ev.Type == "content" {
					shown += ev.Content
				}
			}
			if !strings.Contains(shown, half) {
				t.Fatalf("shown: %q", shown)
			}
			kept := s.Persistence().Messages()
			if last := kept[len(kept)-1]; last.Role != "assistant" || last.Content != half {
				t.Fatalf("the conversation ends with %+v", last)
			}
		})
	}
}

func TestIncompleteIgnoresOtherEvents(t *testing.T) {
	for _, ev := range []StreamEvent{{Type: "content"}, {Type: "done"}, {Type: "error", StopReason: StopLoop}} {
		if err := ev.Incomplete(); err != nil {
			t.Errorf("%+v: %v", ev, err)
		}
	}
	var incomplete *IncompleteError
	if err := (StreamEvent{Type: "done", StopReason: StopLoop}).Incomplete(); !errors.As(err, &incomplete) || incomplete.Reason != StopLoop {
		t.Errorf("err = %v", err)
	}
}

// Asking the council once limited the user's own conversation to one turn.
func TestCouncilQueryKeepsTheSessionsTurnLimit(t *testing.T) {
	s := NewSession("", "mock-model", "test", tool.NewRegistry(noopTool{}))
	s.SetTestClient(&turnsClient{turns: [][]types.RelayStreamEvent{answer("an opinion", "end_turn")}})
	setMaxTurns(s, 25)
	_, _ = councilQuery(t.Context(), s, "mock-model", "which design is better?")
	if got := s.LifecycleSvc().Limits().MaxTurns(); got != 25 {
		t.Fatalf("the session's turn limit is now %d", got)
	}
}

func TestRedactedInputKeepsSecretsOut(t *testing.T) {
	s := NewSession("", "mock-model", "test", tool.NewRegistry(noopTool{}))
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	input, summary := s.Tools().RedactedInput("Bash", map[string]any{"command": "curl -H 'Authorization: token " + secret + "' x"})
	raw, _ := json.Marshal(input)
	if strings.Contains(string(raw), secret) || strings.Contains(summary, secret) {
		t.Fatalf("secret shown: %s / %s", raw, summary)
	}
}
