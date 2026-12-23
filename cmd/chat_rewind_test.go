package cmd

import (
	"slices"
	"strings"
	"testing"

	sessionfeature "github.com/GrayCodeAI/reflect/internal/features/session"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// rewindTestModel builds a chat model whose raw conversation mirrors
// internal/features/session's rewind fixture (including a tool pair)
// and whose display transcript carries the matching entries.
func rewindTestModel(t *testing.T) *chatModel {
	t.Helper()
	isolateChatCommandSweepEnv(t)
	m := newTestChatModel()
	m.session.LoadMessages([]types.RelayMessage{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi there"},
		{Role: "user", Content: "read file.go"},
		{Role: "assistant", Content: " ", ToolUse: []types.ToolCall{{ID: "t1", Name: "Read"}}},
		{Role: "user", Content: "package main", ToolResults: []types.ToolResult{{ToolUseID: "t1", Content: "package main"}}},
		{Role: "assistant", Content: "here's the file"},
		{Role: "user", Content: "now edit it"},
		{Role: "assistant", Content: "done"},
	})
	m.messages = []displayMsg{
		{role: "welcome", content: "welcome"},
		{role: "user", content: "hello"},
		{role: "assistant", content: "hi there"},
		{role: "user", content: "read file.go"},
		{role: "tool_use", content: "Read"},
		{role: "tool_result", content: "package main"},
		{role: "assistant", content: "here's the file"},
		{role: "user", content: "now edit it"},
		{role: "assistant", content: "done"},
	}
	return m
}

func rewindLastMessage(t *testing.T, m *chatModel) displayMsg {
	t.Helper()
	if len(m.messages) == 0 {
		t.Fatal("no messages")
	}
	return m.messages[len(m.messages)-1]
}

func TestRewindNoArgListsCheckpoints(t *testing.T) {
	m := rewindTestModel(t)
	next, _ := m.handleSessionCommand("/rewind", []string{"/rewind"}, "/rewind")
	cm := requireChatModel(t, next)
	last := rewindLastMessage(t, cm)
	if last.role != "system" {
		t.Fatalf("list message role = %q, want system", last.role)
	}
	for _, fragment := range []string{
		"Rewind checkpoints:",
		"> [0] user (msg 0): hello",
		"< [3] assistant (msg 5): here's the file",
		"> [4] user (msg 6): now edit it",
		"Usage: /rewind <n>",
	} {
		if !strings.Contains(last.content, fragment) {
			t.Fatalf("list output %q missing %q", last.content, fragment)
		}
	}
	if cm.pendingRewind != nil {
		t.Fatal("listing must not set a pending rewind")
	}
	if got := len(cm.session.RawMessages()); got != 8 {
		t.Fatalf("listing mutated raw messages: len=%d, want 8", got)
	}
}

func TestRewindNoArgEmptyHistoryListsNothing(t *testing.T) {
	isolateChatCommandSweepEnv(t)
	m := newTestChatModel()
	next, _ := m.handleSessionCommand("/rewind", []string{"/rewind"}, "/rewind")
	cm := requireChatModel(t, next)
	if last := rewindLastMessage(t, cm); !strings.Contains(last.content, "No checkpoints available.") {
		t.Fatalf("empty list = %q, want no-checkpoints message", last.content)
	}
}

// Selecting a checkpoint persists first, asks for confirmation, and
// only a y/yes truncates raw + display through LoadMessages.
func TestRewindSelectThenConfirmTruncates(t *testing.T) {
	m := rewindTestModel(t)
	next, _ := m.handleSessionCommand("/rewind", []string{"/rewind", "2"}, "/rewind 2")
	cm := requireChatModel(t, next)
	if cm.pendingRewind == nil {
		t.Fatal("/rewind 2 must set a pending confirmation")
	}
	if got := len(cm.session.RawMessages()); got != 8 {
		t.Fatalf("selection truncated before confirmation: len=%d, want 8", got)
	}
	if prompt := rewindLastMessage(t, cm); !strings.Contains(prompt.content, "checkpoint [2]") || !strings.Contains(prompt.content, "Type y to confirm") {
		t.Fatalf("confirmation prompt = %q", prompt.content)
	}
	// Persist-first: the on-disk session still holds all 8 messages.
	saved, err := sessionfeature.Load(cm.sessionID)
	if err != nil {
		t.Fatalf("load pre-rewind saved session: %v", err)
	}
	if len(saved.Messages) != 8 {
		t.Fatalf("persist-first saved %d messages, want 8", len(saved.Messages))
	}

	cm.input.SetValue("y")
	confirmed, _ := cm.submitUserMessage()
	if confirmed.pendingRewind != nil {
		t.Fatal("confirmation must clear the pending rewind")
	}
	raw := confirmed.session.RawMessages()
	if len(raw) != 3 || raw[2].Content != "read file.go" {
		t.Fatalf("raw after rewind = %+v, want truncated through msg 2", raw)
	}
	if err := sessionfeature.ValidateToolPairs(raw); err != nil {
		t.Fatalf("rewound raw breaks tool pairs: %v", err)
	}
	// Display trimmed to welcome + the three retained turns + result.
	var roles []string
	for _, d := range confirmed.messages {
		roles = append(roles, d.role)
	}
	want := []string{"welcome", "user", "assistant", "user", "system"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("display roles after rewind = %v, want %v (messages %+v)", roles, want, confirmed.messages)
	}
	if last := rewindLastMessage(t, &confirmed); !strings.Contains(last.content, "Rewound to checkpoint [2]") || !strings.Contains(last.content, "Removed 5 message(s)") {
		t.Fatalf("result message = %q", last.content)
	}
}

func TestRewindCancelLeavesConversationUnchanged(t *testing.T) {
	m := rewindTestModel(t)
	next, _ := m.handleSessionCommand("/rewind", []string{"/rewind", "0"}, "/rewind 0")
	cm := requireChatModel(t, next)
	if cm.pendingRewind == nil {
		t.Fatal("/rewind 0 must set a pending confirmation")
	}
	displayBefore := len(cm.messages)

	cm.input.SetValue("nope")
	cancelled, _ := cm.submitUserMessage()
	if cancelled.pendingRewind != nil {
		t.Fatal("any answer must clear the pending rewind")
	}
	if got := len(cancelled.session.RawMessages()); got != 8 {
		t.Fatalf("cancelled rewind mutated raw messages: len=%d, want 8", got)
	}
	if len(cancelled.messages) != displayBefore+1 {
		t.Fatalf("cancelled rewind display len=%d, want prompt+cancel only (%d)", len(cancelled.messages), displayBefore+1)
	}
	if last := rewindLastMessage(t, &cancelled); !strings.Contains(last.content, "cancelled") {
		t.Fatalf("cancel message = %q", last.content)
	}
}

func TestRewindInvalidArgsAreUsageErrors(t *testing.T) {
	for _, parts := range [][]string{
		{"/rewind", "99"},
		{"/rewind", "-1"},
		{"/rewind", "abc"},
		{"/rewind", "0", "extra"},
	} {
		m := rewindTestModel(t)
		next, _ := m.handleSessionCommand("/rewind", parts, strings.Join(parts, " "))
		cm := requireChatModel(t, next)
		last := rewindLastMessage(t, cm)
		if last.role != "error" || !strings.Contains(last.content, "Usage: /rewind") {
			t.Fatalf("%v: last message = %+v, want usage error", parts, last)
		}
		if cm.pendingRewind != nil {
			t.Fatalf("%v: invalid arg set a pending rewind", parts)
		}
		if got := len(cm.session.RawMessages()); got != 8 {
			t.Fatalf("%v: invalid arg mutated raw messages: len=%d", parts, got)
		}
	}
}

func TestRewindAlreadyAtCheckpoint(t *testing.T) {
	m := rewindTestModel(t)
	next, _ := m.handleSessionCommand("/rewind", []string{"/rewind", "5"}, "/rewind 5")
	cm := requireChatModel(t, next)
	if cm.pendingRewind != nil {
		t.Fatal("already-at-checkpoint must not set a pending rewind")
	}
	if last := rewindLastMessage(t, cm); !strings.Contains(last.content, "Already at checkpoint [5]") {
		t.Fatalf("message = %q, want already-at-checkpoint", last.content)
	}
	if got := len(cm.session.RawMessages()); got != 8 {
		t.Fatalf("raw len=%d, want 8 unchanged", got)
	}
}

// /rewind last preserves the pre-batch-B undo-last-exchange behavior,
// behind the same confirmation.
func TestRewindLastConfirmsAndUndoesExchange(t *testing.T) {
	m := rewindTestModel(t)
	next, _ := m.handleSessionCommand("/rewind", []string{"/rewind", "last"}, "/rewind last")
	cm := requireChatModel(t, next)
	if cm.pendingRewind == nil || !cm.pendingRewind.lastExchange {
		t.Fatalf("pending = %+v, want lastExchange request", cm.pendingRewind)
	}
	cm.input.SetValue("yes")
	done, _ := cm.submitUserMessage()
	raw := done.session.RawMessages()
	if len(raw) != 6 || raw[5].Content != "here's the file" {
		t.Fatalf("raw after /rewind last = %+v, want last exchange removed", raw)
	}
	if err := sessionfeature.ValidateToolPairs(raw); err != nil {
		t.Fatalf("tool pairs after /rewind last: %v", err)
	}
	if last := rewindLastMessage(t, &done); last.content != "Rewound last exchange." {
		t.Fatalf("result message = %q", last.content)
	}
}

// An exchange with tool calls has more than two messages.
func TestDropRemovesWholeExchanges(t *testing.T) {
	m := rewindTestModel(t)
	next, _ := m.handleSessionCommand("/drop", []string{"/drop", "2"}, "/drop 2")
	cm := requireChatModel(t, next)
	if raw := cm.session.RawMessages(); len(raw) != 2 || raw[1].Content != "hi there" {
		t.Errorf("raw after /drop 2 = %+v, want only the first exchange", raw)
	}
	var shown []string
	for _, msg := range cm.messages {
		shown = append(shown, msg.content)
	}
	if want := []string{"welcome", "hello", "hi there", "Dropped 2 exchange(s)."}; !slices.Equal(shown, want) {
		t.Errorf("shown after /drop 2 = %q, want %q", shown, want)
	}
}

func TestRewindWhileWaitingRefusesMutationButLists(t *testing.T) {
	m := rewindTestModel(t)
	m.waiting = true
	next, _ := m.handleSessionCommand("/rewind", []string{"/rewind", "1"}, "/rewind 1")
	cm := requireChatModel(t, next)
	if cm.pendingRewind != nil {
		t.Fatal("mutating rewind while waiting must not pend")
	}
	if last := rewindLastMessage(t, cm); !strings.Contains(last.content, "Wait for the current response") {
		t.Fatalf("message = %q, want wait notice", last.content)
	}
}
