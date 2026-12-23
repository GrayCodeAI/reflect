package cmd

import (
	"context"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/harness/profile"
)

func sendMsg(t *testing.T, m *chatModel, msg tea.Msg) (*chatModel, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	switch got := next.(type) {
	case chatModel:
		return &got, cmd
	case *chatModel:
		return got, cmd
	}
	t.Fatalf("unexpected model %T", next)
	return nil, nil
}

// The spinner line says "(esc stop)".
func TestEscStopsTheRunningTurn(t *testing.T) {
	m := newTestChatModel()
	stopped := false
	m.waiting, m.cancel = true, func() { stopped = true }
	m, _ = sendMsg(t, m, thinkingMsg("hm"))
	m, _ = sendMsg(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if !stopped || m.waiting {
		t.Fatalf("stopped = %v, waiting = %v", stopped, m.waiting)
	}
	m, _ = sendMsg(t, m, streamErrMsg{err: context.Canceled})
	for _, msg := range m.messages {
		if msg.role == "error" {
			t.Errorf("stopping a turn is reported as an error: %s", msg.content)
		}
	}
}

// A tool may need a moment to end after Esc. Its turn then drops the unfinished
// call and all that follows it, and reports its end.
func TestPromptAfterStopIsNotLostWithTheStoppedTurn(t *testing.T) {
	isolateChatCommandSweepEnv(t)
	plan := mountedHarness.Swap(&profile.Plan{}) // no model setup needed
	t.Cleanup(func() { mountedHarness.Store(plan) })
	m := newTestChatModel()
	m.sessionBootstrapDone = true
	started := 0
	m.testStreamStarter = func() { started++ }
	m.waiting, m.cancel = true, func() {}
	m, _ = sendMsg(t, m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})

	m.input.SetValue("fix the tests instead")
	m, _ = sendMsg(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if started != 0 || m.session.MessageCount() != 0 {
		t.Errorf("a second turn started next to the first (%d messages)", m.session.MessageCount())
	}
	m, _ = sendMsg(t, m, streamDoneMsg{})
	if started != 1 || !m.waiting || m.session.MessageCount() != 1 {
		t.Errorf("started = %d, waiting = %v, messages = %d; want the prompt to run now", started, m.waiting, m.session.MessageCount())
	}
}

func TestCommandPaletteRunsTheChosenCommand(t *testing.T) {
	isolateChatCommandSweepEnv(t)
	m := newTestChatModel()
	m.commandPalette = NewCommandPalette(80)
	m.commandPalette.Open()
	for _, r := range "quit" {
		m, _ = sendMsg(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if sel := m.commandPalette.Selected(); sel == nil || sel.Action != "/quit" {
		t.Fatalf("selected %+v", sel)
	}
	m, cmd := sendMsg(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatalf("quitting = %v, but the program was not told to end", m.quitting)
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("the command of /quit does not end the program")
	}
}
