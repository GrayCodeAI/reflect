package cmd

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestNativeToolPlugins_RegistersSpecWorkflowTools(t *testing.T) {
	plugins := nativeToolPlugins()
	seen := make(map[string]bool, len(plugins))
	for _, p := range plugins {
		if p.tool != nil {
			seen[p.tool.Name()] = true
		}
	}
	for _, want := range []string{"Proposal", "Design", "SpecInterview", "Specify", "Plan", "Tasks", "ApproveImplementation"} {
		if !seen[want] {
			t.Errorf("nativeToolPlugins missing required spec tool %q", want)
		}
	}
}

func TestChatModel_AskUserQuestion_SingleSelectAndMultiSelectAndOther(t *testing.T) {
	t.Run("single select via down and enter", func(t *testing.T) {
		m := newTestChatModel()
		resp := make(chan string, 1)
		errResp := make(chan error, 1)

		next, _ := m.Update(askUserMsg{
			question:   "Pick database",
			options:    []string{"SQLite", "Postgres"},
			allowOther: true,
			response:   resp,
			errResp:    errResp,
		})
		next, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		next, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

		got := <-resp
		if got != "Postgres" {
			t.Fatalf("got %q, want Postgres", got)
		}
		if next.(chatModel).askReq != nil {
			t.Fatal("expected askReq cleared after answer")
		}
	})

	t.Run("multi select via space and number hotkeys", func(t *testing.T) {
		m := newTestChatModel()
		resp := make(chan string, 1)
		errResp := make(chan error, 1)

		next, _ := m.Update(askUserMsg{
			question:    "Pick targets",
			options:     []string{"CLI", "Web", "Daemon"},
			multiSelect: true,
			allowOther:  false,
			response:    resp,
			errResp:     errResp,
		})
		next, _ = next.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
		next, _ = next.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
		next, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if next.(chatModel).askReq != nil {
			t.Fatal("expected askReq cleared after multi-select submit")
		}

		got := <-resp
		if got != "CLI, Daemon" {
			t.Fatalf("got %q, want %q", got, "CLI, Daemon")
		}
	})

	t.Run("other custom text and esc back", func(t *testing.T) {
		m := newTestChatModel()
		resp := make(chan string, 1)
		errResp := make(chan error, 1)

		next, _ := m.Update(askUserMsg{
			question:   "Pick style",
			options:    []string{"Minimal", "Dense"},
			allowOther: true,
			response:   resp,
			errResp:    errResp,
		})
		// Option 3 is Other
		next, _ = next.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
		cm := next.(chatModel)
		if cm.askReq == nil || !cm.askReq.enteringOther {
			t.Fatal("expected enteringOther=true after picking Other")
		}
		// Esc returns to option list without cancelling
		next, _ = cm.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		cm = next.(chatModel)
		if cm.askReq == nil || cm.askReq.enteringOther {
			t.Fatal("expected Esc in Other mode to return to option picker")
		}
		// Re-enter Other and submit custom text
		next, _ = cm.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
		cm = next.(chatModel)
		cm.input.SetValue("Editorial magazine")
		next, _ = cm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if next.(chatModel).askReq != nil {
			t.Fatal("expected askReq cleared after Other submit")
		}

		got := <-resp
		if got != "Editorial magazine" {
			t.Fatalf("got %q, want %q", got, "Editorial magazine")
		}
	})

	t.Run("esc cancels with cancelMessage", func(t *testing.T) {
		m := newTestChatModel()
		resp := make(chan string, 1)
		errResp := make(chan error, 1)

		next, _ := m.Update(askUserMsg{
			question:      "Proceed?",
			options:       []string{"Yes", "No"},
			cancelMessage: "interview paused by user",
			response:      resp,
			errResp:       errResp,
		})
		next, _ = next.Update(tea.KeyPressMsg{Code: tea.KeyEscape})

		err := <-errResp
		if err == nil || err.Error() != "interview paused by user" {
			t.Fatalf("got cancel err %v, want 'interview paused by user'", err)
		}
		if next.(chatModel).askReq != nil {
			t.Fatal("expected askReq cleared on cancel")
		}
	})
}
