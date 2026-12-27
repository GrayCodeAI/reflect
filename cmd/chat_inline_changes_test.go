package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/hunkreview"
)

func TestInlineChangeSurvivesCollapsedGroup(t *testing.T) {
	m := newTestChatModel()
	first, _ := m.handleToolUse(toolUseMsg{name: "Patch", id: "edit"})
	cm := requireChatModel(t, first)
	next, _ := cm.handleToolResult(toolResultMsg{name: "Patch", id: "edit", content: "routine result", changes: []engine.FileChange{
		{Path: "hello.go", Line: 21, Old: "same\nunsafe\n", New: "same\nsafer\x1b]0;forged\a\n"},
		{Path: "new.go", Line: 1, Created: true, New: "package main\n"},
	}})
	got := requireChatModel(t, next)
	start := len(got.messages) - 2
	block := nextDisplayBlock(got.messages, start, len(got.messages))
	for _, expanded := range []bool{true, false} {
		view := renderDisplayBlock(got.messages, block, 92, map[int]bool{start: expanded})
		for _, s := range []string{"hello.go", "line 21", "- unsafe", "+ safer", "new.go", "+ package main"} {
			if !strings.Contains(view, s) {
				t.Errorf("missing %q in %q", s, view)
			}
		}
		if strings.Contains(view, "forged") || !expanded && strings.Contains(view, "routine result") {
			t.Errorf("unexpected content in %q", view)
		}
	}
	if got.messages[start+1].content != "routine result" {
		t.Fatal("preview changed the tool output")
	}
}

func TestHunksUseAlreadyRecordedChanges(t *testing.T) {
	m := newTestChatModel()
	m.sessionID = "chat"
	dir := t.TempDir()
	tracker := hunkreview.NewTrackerWithShadow(dir, "private", t.TempDir())
	m.session.SetHunkTracker(tracker)
	if err := tracker.BeginTurn(context.Background()); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "new.txt")
	tracker.BeforeMutate(p)
	if err := os.WriteFile(p, []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tracker.AfterMutate(p)
	m.input.SetValue("/hunks")
	m, _ = sendMsg(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if shipTrackerForModel(m) != tracker || m.hunkPicker == nil || !m.hunkPicker.IsOpen() || len(m.hunkPicker.hunks) != 1 {
		t.Fatal("review lost the private patch set")
	}
}

func TestManualCheckpointAndCouncilCanStopBeforeExecution(t *testing.T) {
	for _, command := range []string{"checkpoint", "council"} {
		t.Run(command, func(t *testing.T) {
			m := newTestChatModel()
			m.session.SetWorkingDir(t.TempDir())
			c, ok := subcommandRegistry.Lookup(command)
			if !ok {
				t.Fatal("missing command")
			}
			next, work := c.Handle(m, []string{"sample"}, "/"+command+" sample")
			got := requireChatModel(t, next)
			if work == nil || got.shell == nil || got.waiting {
				t.Fatal("blocked the UI")
			}
			got.input.SetValue("my draft")
			stopped, _ := sendMsg(t, got, tea.KeyPressMsg{Code: tea.KeyEsc})
			done, _ := sendMsg(t, stopped, work())
			if done.shell != nil || done.input.Value() != "my draft" || done.session.MessageCount() != 0 || !strings.Contains(done.messages[len(done.messages)-1].content, "cancelled") {
				t.Fatal("failed to stop cleanly")
			}
		})
	}
}
