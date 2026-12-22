package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/compact"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/relay/llm"
)

// stepClient asks for two tool calls in every step and then answers.
type stepClient struct {
	steps    int
	summary  string // what it answers when asked for a summary
	tokens   int    // the prompt size it reports
	requests [][]types.RelayMessage
	prompts  []string // what it was asked to summarize
}

func (c *stepClient) ManagesResilience() bool { return true }

func (c *stepClient) Chat(_ context.Context, messages []types.RelayMessage, _ types.ChatOptions) (*types.RelayResponse, error) {
	c.prompts = append(c.prompts, messages[0].Content)
	return &types.RelayResponse{Content: c.summary}, nil
}

func (c *stepClient) StreamChatContinue(_ context.Context, messages []types.RelayMessage, _ types.ChatOptions, _ types.ContinuationConfig) (*types.StreamResult, error) {
	c.requests = append(c.requests, cloneMessages(messages))
	step := len(c.requests)
	done := types.RelayStreamEvent{Type: "done", StopReason: "end_turn", Usage: &types.RelayUsage{PromptTokens: c.tokens}}
	events := []types.RelayStreamEvent{{Type: "content", Content: "The page works."}, done}
	if step <= c.steps {
		done.StopReason = "tool_use"
		events = nil
		for _, side := range []string{"left", "right"} {
			events = append(events, types.RelayStreamEvent{Type: "tool_call", ToolCall: &types.ToolCall{
				ID: fmt.Sprintf("%s-%d", side, step), Name: "Read", Arguments: map[string]any{"side": side, "step": step},
			}})
		}
		events = append(events, done)
	}
	ch := make(chan types.RelayStreamEvent, len(events))
	for _, ev := range events {
		ch <- ev
	}
	close(ch)
	return &types.StreamResult{Events: ch}, nil
}

// nativeStepClient is a stepClient whose provider compacts by itself.
type nativeStepClient struct{ *stepClient }

func (nativeStepClient) NativeCompaction(context.Context, string, string) bool { return true }

func (c nativeStepClient) CompactNative(context.Context, llm.NativeCompactionRequest) (string, error) {
	return c.summary, nil
}

// stepTool names its call in its output. The one of step big is long.
type stepTool struct{ big int }

func (stepTool) Name() string               { return "Read" }
func (stepTool) Description() string        { return "test tool" }
func (stepTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (st stepTool) Execute(_ context.Context, input json.RawMessage) (string, error) {
	var p struct {
		Side string
		Step int
	}
	if err := json.Unmarshal(input, &p); err != nil {
		return "", err
	}
	out := fmt.Sprintf("%s of step %d", p.Side, p.Step)
	if p.Step == st.big && p.Side == "right" {
		out = strings.Repeat("something else to know\n", 500) + out
	}
	return out, nil
}

// A run can outgrow the context by itself. Compaction must leave the agent what
// it works on and what it just learned, in a form that providers accept: no
// result without its call.
func TestCompactionDuringALongRun(t *testing.T) {
	const summary = "The user asked for a page. The agent looked at many files."
	for _, tc := range []struct {
		name          string
		steps, tokens int
		summary       string
		big           int
		native        bool
	}{
		{name: "many messages", steps: 40, summary: summary},
		{name: "many messages without a summary", steps: 40},
		{name: "a long result", steps: 40, big: 31, summary: summary},
		{name: "a long result without a summary", steps: 40, big: 31},
		{name: "full by the provider's count", steps: 12, tokens: 120_000, summary: summary},
		{name: "full by the provider's count without a summary", steps: 12, tokens: 120_000},
		{name: "compacted by the provider", steps: 12, tokens: 120_000, summary: summary, native: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &stepClient{steps: tc.steps, summary: tc.summary, tokens: tc.tokens}
			var chat ChatClient = client
			if tc.native {
				chat = nativeStepClient{client}
			}
			s := NewSessionWithClient(chat, "test", "test-model", "", tool.NewRegistry(stepTool{big: tc.big}), false)
			s.SetContextWindowCached(128_000)
			s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
			s.Persistence().SetRawMessages(makeMessages(4))
			task := "Fix the login page. " + strings.Repeat("Leave the API as it is. ", 30)
			s.AddUser(task)
			events, err := s.Stream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			compacted := 0
			for ev := range events {
				if ev.Type == "compact" {
					compacted++
				}
			}
			if compacted == 0 {
				t.Fatal("the run was never compacted")
			}
			if len(client.requests) != tc.steps+1 {
				t.Errorf("the run took %d requests, want %d", len(client.requests), tc.steps+1)
			}
			for i, request := range client.requests {
				if ids := resultsWithoutCall(request); len(ids) > 0 {
					t.Errorf("request %d has results without a call: %v", i, ids)
				}
				if !slices.ContainsFunc(request, func(m types.RelayMessage) bool { return m.Role == "user" && m.Content == task }) {
					t.Errorf("request %d does not have the task", i)
				}
				last := request[len(request)-1]
				if newest := fmt.Sprintf("right of step %d", i); i > 0 && (len(last.ToolResults) == 0 || !strings.HasSuffix(last.ToolResults[0].Content, newest)) {
					t.Errorf("request %d ends with %.60q, want the %s", i, last.Content, newest)
				}
				if t.Failed() {
					return
				}
			}
		})
	}
}

func resultsWithoutCall(msgs []types.RelayMessage) []string {
	var ids []string
	open := map[string]bool{}
	for _, msg := range msgs {
		if len(msg.ToolResults) == 0 {
			clear(open)
		}
		for _, call := range msg.ToolUse {
			open[call.ID] = true
		}
		for _, result := range msg.ToolResults {
			if !open[result.ToolUseID] {
				ids = append(ids, result.ToolUseID)
			}
		}
	}
	return ids
}

// The estimate leaves out the system prompt and the tools, so a context that is
// full by the provider's count, or that the user wants compacted, may seem small.
func TestCompactionSummarizesBelowTheEstimatedThreshold(t *testing.T) {
	const summary = "The user asked for a page. The agent looked at many files."
	newSession := func() *Session {
		s := NewSessionWithClient(&stepClient{summary: summary}, "test", "test-model", "", nil, false)
		s.SetContextWindowCached(128_000)
		s.Persistence().SetRawMessages(makeMessages(40))
		return s
	}
	check := func(s *Session, strategy string) {
		t.Helper()
		if first := s.RawMessages()[0].Content; strategy != "smart" || !strings.HasPrefix(first, compact.PriorSummaryPrefix) {
			t.Errorf("strategy = %s, first message = %.60q, want a summary", strategy, first)
		}
	}

	s := newSession()
	strategy, _, _, err := s.CompactConversation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check(s, strategy)

	s = newSession()
	s.recordPressureSample(&types.RelayUsage{PromptTokens: 120_000})
	strategy, _ = s.ManageContextBeforeTurn(t.Context())
	check(s, strategy)
}

// All that is left of the start of a long conversation is the summary. The next
// compaction must build on all of it.
func TestCompactionKeepsTheEarlierSummary(t *testing.T) {
	const fact = "The server listens on port 4711."
	question := func(i int) types.RelayMessage {
		return types.RelayMessage{Role: "user", Content: fmt.Sprintf("%d: how does part %d talk to the ledger, and why was it split?", i, i*7)}
	}
	for name, longResult := range map[string][2]bool{
		"plain, then with a long result": {false, true},
		"with a long result, then plain": {true, false},
	} {
		t.Run(name, func(t *testing.T) {
			client := &stepClient{summary: strings.Repeat("The agent read one more file. ", 40) + fact}
			s := NewSessionWithClient(client, "test", "test-model", "", nil, false)
			for _, long := range longResult {
				client.prompts = nil
				msgs := s.RawMessages()
				for i := range 30 {
					answer := fmt.Sprintf("Part %d posts to it through a queue, because of locking problems in release %d.", i*7, i)
					if long && i == 28 {
						answer = strings.Repeat("something else to know\n", 2000)
					}
					msgs = append(msgs, question(i), types.RelayMessage{Role: "assistant", Content: answer})
				}
				s.Persistence().SetRawMessages(msgs)
				s.smartCompact(t.Context())
			}
			if !slices.ContainsFunc(client.prompts, func(p string) bool { return strings.Contains(p, fact) }) {
				t.Errorf("the second summary was made without the end of the first one, from %.200q", client.prompts)
			}
		})
	}
}

// Running the same command again and again makes a conversation that needs no
// model to become short. What is left must be the conversation, and not what
// the model would have been told.
func TestSummaryOfARepetitiveRun(t *testing.T) {
	const request, answer = "Make the tests pass, but leave the parser alone.", "The user wants the tests to pass."
	for name, warnings := range map[string]int{"short": 1, "long": 20} {
		t.Run(name, func(t *testing.T) {
			s := NewSessionWithClient(&stepClient{summary: answer}, "test", "test-model", "", nil, false)
			msgs := []types.RelayMessage{{Role: "user", Content: request}}
			output := strings.Repeat("warning: unused variable: `x`\n  --> src/main.rs:10:9\n", warnings) + "error: test failed, to rerun pass `--lib`"
			for i := range 60 {
				id := fmt.Sprintf("call-%d", i)
				msgs = append(msgs,
					types.RelayMessage{Role: "assistant", Content: "Let me run the tests again.", ToolUse: []types.ToolCall{{ID: id, Name: "Bash"}}},
					types.RelayMessage{Role: "user", Content: output, ToolResults: []types.ToolResult{{ToolUseID: id, Content: output}}})
			}
			summary := s.generateSummary(t.Context(), msgs)
			if strings.Contains(summary, "Do NOT call any tools") {
				t.Errorf("the summary forbids the agent to use tools: %.120q", summary)
			}
			if summary != answer && !strings.Contains(summary, request) {
				t.Errorf("the summary does not have the request: %.120q", summary)
			}
		})
	}
}
