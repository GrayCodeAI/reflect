package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestRelevancePruneStrategy_ShouldTrigger(t *testing.T) {
	s := &RelevancePruneStrategy{}
	if s.ShouldTrigger(makeMessages(5), 200000, 100000) {
		t.Error("should not trigger with few messages")
	}
	if !s.ShouldTrigger(makeMessages(30), 200000, 100000) {
		t.Error("should trigger with many messages over threshold")
	}
}

func TestRelevancePruneStrategy_Compact(t *testing.T) {
	sess := NewSessionWithClient(NewMockClientForTest(), "test", "test-model", "", nil, false)
	// A long transcript; last user message is the task context.
	var msgs []types.RelayMessage
	for i := 0; i < 60; i++ {
		msgs = append(msgs, types.RelayMessage{Role: "user", Content: "unrelated filler content that has no shared keywords"})
	}
	msgs = append(msgs, types.RelayMessage{Role: "user", Content: "refactor the payment module and update all tests"})
	sess.Persistence().SetRawMessages(msgs)

	s := &RelevancePruneStrategy{TargetTokens: 200}
	result, err := s.Compact(context.Background(), sess)
	if err != nil {
		t.Fatal(err)
	}
	if result.Strategy != "relevance" {
		t.Fatalf("strategy = %q, want relevance", result.Strategy)
	}
	// It must not crash and must return a sane result; the final user message
	// should survive.
	after := sess.Persistence().RawMessages()
	if len(after) == 0 {
		t.Fatal("no messages after pruning")
	}
	found := false
	for _, m := range after {
		if m.Content == "refactor the payment module and update all tests" {
			found = true
		}
	}
	if !found {
		t.Fatal("task-context user message was dropped")
	}
}

// Automatic compaction prunes by relevance when the context is full at exactly
// twenty messages. What is left must be a conversation providers accept.
func TestRelevancePruningKeepsWholeToolStepsInOrder(t *testing.T) {
	s := NewSessionWithClient(&stepClient{}, "test", "test-model", "", nil, false)
	s.SetContextWindowCached(16_000)
	raw := []types.RelayMessage{{Role: "user", Content: "Fix the login page."}}
	for i := range 9 {
		id, output := fmt.Sprintf("call-%d", i), strings.Repeat(fmt.Sprintf("line of file %d\n", i), 1000)
		raw = append(raw,
			types.RelayMessage{Role: "assistant", ToolUse: []types.ToolCall{{ID: id, Name: "Bash", Arguments: map[string]any{"command": "cat " + id}}}},
			types.RelayMessage{Role: "user", Content: output, ToolResults: []types.ToolResult{{ToolUseID: id, Content: output}}})
	}
	raw = append(raw, types.RelayMessage{Role: "user", Content: "Now fix the logout page too."})
	s.Persistence().SetRawMessages(raw)

	if strategy, _ := s.ManageContextBeforeTurn(t.Context()); strategy != "relevance" {
		t.Fatalf("strategy = %q, want relevance", strategy)
	}
	after := s.RawMessages()
	if ids := resultsWithoutCall(after); len(ids) > 0 {
		t.Errorf("results without a call: %v", ids)
	}
	describe := func(msg types.RelayMessage) string {
		text := fmt.Sprintf("%s %.20q", msg.Role, msg.Content)
		for _, call := range msg.ToolUse {
			text += " calls " + call.ID
		}
		for _, result := range msg.ToolResults {
			text += " answers " + result.ToolUseID
		}
		return text
	}
	var got, all []string
	for _, msg := range after[1:] { // the first one says that something is missing
		got = append(got, describe(msg))
	}
	next := 0
	for _, msg := range raw {
		all = append(all, describe(msg))
		if next < len(got) && got[next] == describe(msg) {
			next++
		}
	}
	if next < len(got) {
		t.Fatalf("message %q is changed or out of order", got[next])
	}
	if newest := all[len(all)-3:]; len(got) < 3 || !slices.Equal(got[len(got)-3:], newest) {
		t.Errorf("left %q, want at least %q", got, newest)
	}
}

func TestToPruneMessagesAdapter(t *testing.T) {
	msgs := []types.RelayMessage{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "ok", ToolUse: []types.ToolCall{{Name: "Bash"}}},
		{Role: "user", Content: "err", ToolResults: []types.ToolResult{{IsError: true}}},
	}
	pruned := toPruneMessages(msgs, time.Now())
	if len(pruned) != 3 {
		t.Fatalf("len = %d", len(pruned))
	}
	if !pruned[1].HasToolCall {
		t.Fatal("tool-use message should be flagged as tool call")
	}
	if !pruned[2].IsError {
		t.Fatal("error result should be flagged as error")
	}
}
