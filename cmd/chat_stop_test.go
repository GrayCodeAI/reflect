package cmd

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine"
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

func TestBackgroundStopKeepsDraftAndRecoveryMessage(t *testing.T) {
	isolateChatCommandSweepEnv(t)
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEsc}, {Code: 'c', Mod: tea.ModCtrl}} {
		m := newTestChatModel()
		m.input.SetValue("keep these notes")
		m.messages = []displayMsg{{role: "user", content: "first message"}}
		var status strings.Builder
		m.programStatus = newProgramStatus(&status, "rove", true)
		specStopped, workersStopped := false, false
		m.loopIsSpec, m.loopID = true, 3
		m.loopCancel = func() { specStopped = true }
		m.parallelCancel = func() { workersStopped = true }
		m.programStatus.report(m)
		m, _ = sendMsg(t, m, key)
		if !specStopped || !workersStopped || m.quitting || m.input.Value() != "keep these notes" || m.messages[0].content != "first message" {
			t.Fatalf("key %s did not stop jobs and preserve the draft and conversation", key.String())
		}
		if !strings.Contains(status.String(), "state=working") || !strings.Contains(status.String(), "state=clear") {
			t.Fatalf("missing background activity status %q", status.String())
		}
		m, _ = sendMsg(t, m, specLoopDoneMsg{
			id: 3, err: context.Canceled, res: engine.SpecLoopResult{
				Steps: []engine.SpecLoopStep{{VerifyDetail: "worktree kept at /example/retained"}},
			},
		})
		if !strings.Contains(m.messages[len(m.messages)-1].content, "/example/retained") {
			t.Fatal("interruption hid recovery details")
		}
	}
}

func TestBackgroundStopIgnoresOldMessages(t *testing.T) {
	isolateChatCommandSweepEnv(t)
	m := newTestChatModel()
	next, _ := m.handleCommand("/loop 1h /cost")
	m = requireChatModel(t, next)
	first := m.loopID
	if m.loopCancel == nil {
		t.Fatal("missing loop cancellation")
	}
	m, _ = sendMsg(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.loopCancel != nil {
		t.Fatal("loop stayed active")
	}
	next, _ = m.handleCommand("/loop 1h /cost")
	m = requireChatModel(t, next)
	defer m.loopCancel()
	count := len(m.messages)
	m, _ = sendMsg(t, m, loopTickMsg{id: first, command: "/clear"})
	m, _ = sendMsg(t, m, specLoopDoneMsg{id: first})
	if m.loopCancel == nil || len(m.messages) != count {
		t.Fatal("late background events touched a replacement loop")
	}
	m, _ = sendMsg(t, m, loopTickMsg{id: m.loopID, command: "/cost"})
	if len(m.messages) == count {
		t.Fatal("the current run's tick was lost")
	}
}

func TestBackgroundStopRejectsInvalidInterval(t *testing.T) {
	for _, interval := range []string{"0s", "-50s"} {
		m := newTestChatModel()
		next, _ := m.handleCommand("/loop " + interval + " /cost")
		m = requireChatModel(t, next)
		if m.loopCancel != nil || len(m.messages) == 0 || m.messages[0].role != "error" {
			t.Fatalf("expected a validation error for %s", interval)
		}
	}
}

func TestBackgroundStopOnQuit(t *testing.T) {
	isolateChatCommandSweepEnv(t)
	m := newTestChatModel()
	stopped := false
	m.loopCancel = func() { stopped = true }
	m, _ = sendMsg(t, m, tea.QuitMsg{})
	if !stopped || !m.quitting {
		t.Fatal("quit left the background run active")
	}
}
