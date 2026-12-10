package cmd

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestFollowUpRegisteredInCatalog(t *testing.T) {
	if _, ok := subcommandRegistry.Lookup("follow-up"); !ok {
		t.Fatal("/follow-up must have a registered handler (catalog parity)")
	}
	found := false
	for _, c := range slashCommands() {
		if c == "/follow-up" {
			found = true
		}
	}
	if !found {
		t.Fatal("slashCommands() must advertise /follow-up")
	}
}

func TestParseFollowUpCommand(t *testing.T) {
	tests := []struct {
		input   string
		content string
		ok      bool
	}{
		{"/follow-up run the linter", "run the linter", true},
		{"/FOLLOW-UP  spaces  kept", "spaces  kept", true},
		{"/follow-up", "", true},
		{"/follow-up   ", "", true},
		{"/follow", "", false},
		{"/follow-upx nope", "", false},
		{"hello", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		content, ok := parseFollowUpCommand(tt.input)
		if ok != tt.ok || content != tt.content {
			t.Errorf("parseFollowUpCommand(%q) = (%q, %v), want (%q, %v)", tt.input, content, ok, tt.content, tt.ok)
		}
	}
}

// Queues during a run and delivers once at run end: the slash producer
// feeds Session.FollowUp (never the deferred queue, never steering), and
// the existing stream-done drain auto-starts it as the next turn.
func TestFollowUpCommandQueuesDuringRunAndDeliversOnceAtRunEnd(t *testing.T) {
	isolateSteeringTestState(t)

	m := newTestChatModel()
	m.waiting = true

	result, _ := m.handleCommand("/follow-up also run the linter")
	m = requireChatModel(t, result)

	if !m.waiting {
		t.Fatal("queueing a follow-up must not disturb the active run")
	}
	if len(m.messageQueue) != 0 {
		t.Fatalf("follow-up must not land on the deferred queue while typed modes are on: %v", m.messageQueue)
	}
	sq := m.session.Persistence().Steering()
	if sq == nil || !sq.HasPending() {
		t.Fatal("follow-up should be pending on the session queues")
	}
	if sq.HasSteering() {
		t.Fatal("follow-up must not be pending as mid-run steering")
	}
	if got := lastSystemMessage(m.messages); !strings.Contains(got, "Follow-up queued for after this run: also run the linter") {
		t.Fatalf("status line = %q, want follow-up queued confirmation", got)
	}

	result, _ = m.Update(streamDoneMsg{})
	m = requireChatModel(t, result)

	if !m.waiting {
		t.Fatal("drained follow-up should auto-start the next turn at run end")
	}
	if got := lastMessageByRole(m.messages, "user"); got != "also run the linter" {
		t.Fatalf("last user message = %q, want the follow-up text", got)
	}
	if len(m.messageQueue) != 0 {
		t.Fatalf("deferred queue = %v, want empty (delivered once)", m.messageQueue)
	}
	if again := m.session.DrainFollowUps(); len(again) != 0 {
		t.Fatalf("follow-up delivered twice: second drain = %v", again)
	}
	if sq.HasPending() {
		t.Fatal("follow-up copies must be fully drained at run end")
	}
}

// Typing /follow-up and pressing Enter while waiting must intercept
// before steering: the text queues as a follow-up, it is not spliced
// into the live run.
func TestFollowUpTypedWhileWaitingIsNotSteered(t *testing.T) {
	isolateSteeringTestState(t)

	m := newTestChatModel()
	m.waiting = true
	m.input.SetValue("/follow-up and summarize")

	result, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = requireChatModel(t, result)

	if got := m.input.Value(); got != "" {
		t.Fatalf("input should be cleared after follow-up submit, got %q", got)
	}
	sq := m.session.Persistence().Steering()
	if sq != nil && sq.HasSteering() {
		t.Fatal("/follow-up text must not be enqueued as steering")
	}
	if got := m.session.DrainFollowUps(); len(got) != 1 || got[0] != "and summarize" {
		t.Fatalf("DrainFollowUps = %v, want [and summarize]", got)
	}
	if got := lastSystemMessage(m.messages); !strings.Contains(got, "Follow-up queued for after this run: and summarize") {
		t.Fatalf("status line = %q, want follow-up queued confirmation (no steering line)", got)
	}
}

// Alt+Enter while waiting queues the drafted input as a follow-up.
func TestFollowUpAltEnterQueuesWhileWaiting(t *testing.T) {
	isolateSteeringTestState(t)

	m := newTestChatModel()
	m.waiting = true
	m.input.SetValue("after the run please")

	result, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
	m = requireChatModel(t, result)

	if got := m.input.Value(); got != "" {
		t.Fatalf("input should be cleared after Alt+Enter follow-up, got %q", got)
	}
	if sq := m.session.Persistence().Steering(); sq != nil && sq.HasSteering() {
		t.Fatal("Alt+Enter text must not be enqueued as steering")
	}
	if got := m.session.DrainFollowUps(); len(got) != 1 || got[0] != "after the run please" {
		t.Fatalf("DrainFollowUps = %v, want [after the run please]", got)
	}
	if got := lastSystemMessage(m.messages); !strings.Contains(got, "Follow-up queued for after this run: after the run please") {
		t.Fatalf("status line = %q, want follow-up queued confirmation", got)
	}
}

// Idle /follow-up behaves like a normal prompt: it submits immediately
// and queues nothing. (configureReadyChatState supplies a fake model
// credential so the normal submit path passes its setup gate.)
func TestFollowUpCommandIdleSubmitsNormally(t *testing.T) {
	configureReadyChatState(t)

	m := newTestChatModel()
	if m.waiting {
		t.Fatal("fixture model must start idle")
	}

	result, _ := m.handleCommand("/follow-up hello idle world")
	m = requireChatModel(t, result)

	if !m.waiting {
		t.Fatal("idle follow-up must submit as a normal prompt and start a run")
	}
	if got := lastMessageByRole(m.messages, "user"); got != "hello idle world" {
		t.Fatalf("last user message = %q, want the follow-up text submitted verbatim", got)
	}
	if got := m.session.DrainFollowUps(); len(got) != 0 {
		t.Fatalf("idle follow-up must not queue a follow-up: %v", got)
	}
	if len(m.messageQueue) != 0 {
		t.Fatalf("idle follow-up must not use the deferred queue: %v", m.messageQueue)
	}
}

// Idle Alt+Enter keeps the pre-existing KeyEnter behaviour: a normal
// submit (the alt+enter follow-up gesture only applies while waiting).
func TestFollowUpAltEnterIdleSubmitsNormally(t *testing.T) {
	configureReadyChatState(t)

	m := newTestChatModel()
	m.input.SetValue("plain prompt")

	result, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
	m = requireChatModel(t, result)

	if !m.waiting {
		t.Fatal("idle Alt+Enter must submit as a normal prompt")
	}
	if got := lastMessageByRole(m.messages, "user"); got != "plain prompt" {
		t.Fatalf("last user message = %q, want plain prompt", got)
	}
	if got := m.session.DrainFollowUps(); len(got) != 0 {
		t.Fatalf("idle Alt+Enter must not queue a follow-up: %v", got)
	}
}

func TestFollowUpCommandEmptyShowsUsage(t *testing.T) {
	isolateSteeringTestState(t)

	m := newTestChatModel()
	m.waiting = true

	result, _ := m.handleCommand("/follow-up")
	m = requireChatModel(t, result)

	if got := lastMessageByRole(m.messages, "error"); !strings.Contains(got, "Usage: /follow-up <text>") {
		t.Fatalf("error message = %q, want usage guidance", got)
	}
	if got := m.session.DrainFollowUps(); len(got) != 0 {
		t.Fatalf("empty follow-up must queue nothing: %v", got)
	}
	if len(m.messageQueue) != 0 {
		t.Fatalf("empty follow-up must not use the deferred queue: %v", m.messageQueue)
	}
}

// REFLECT_QUEUE_MODES=0 legacy fallback: Session.FollowUp is not called
// (the legacy loop drain-all would splice it mid-run); the text lands on
// the deferred queue, the status line explains the legacy mode, and the
// stream-done path delivers it once as the next turn.
func TestFollowUpCommandLegacyModeQueuesDeferred(t *testing.T) {
	isolateSteeringTestState(t)
	t.Setenv("REFLECT_QUEUE_MODES", "0")

	m := newTestChatModel()
	m.waiting = true

	result, _ := m.handleCommand("/follow-up legacy note")
	m = requireChatModel(t, result)

	if len(m.messageQueue) != 1 || m.messageQueue[0] != "legacy note" {
		t.Fatalf("deferred queue = %v, want [legacy note]", m.messageQueue)
	}
	if sq := m.session.Persistence().Steering(); sq != nil && sq.HasPending() {
		t.Fatal("legacy follow-up must not touch the steering queue (it would splice mid-run)")
	}
	if got := m.session.DrainFollowUps(); len(got) != 0 {
		t.Fatalf("legacy follow-up must not record a typed follow-up: %v", got)
	}
	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "REFLECT_QUEUE_MODES=0") || !strings.Contains(got, "legacy") {
		t.Fatalf("status line = %q, want legacy-mode explanation naming REFLECT_QUEUE_MODES=0", got)
	}

	result, _ = m.Update(streamDoneMsg{})
	m = requireChatModel(t, result)

	if !m.waiting {
		t.Fatal("legacy follow-up should auto-start the next turn at run end")
	}
	if got := lastMessageByRole(m.messages, "user"); got != "legacy note" {
		t.Fatalf("last user message = %q, want legacy note delivered once", got)
	}
	if len(m.messageQueue) != 0 {
		t.Fatalf("deferred queue = %v, want empty after delivery", m.messageQueue)
	}
}
