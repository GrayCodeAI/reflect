package cmd

import (
	"context"
	"testing"

	tea "charm.land/bubbletea/v2"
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
