package cmd

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/session"
)

// The conversation graph records the prompts, not the answers of the agent
// loop. Forking must not rebuild the conversation from it.
func TestForkCommandKeepsConversation(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	m := newTestChatModel()
	graph, err := session.OpenConversationGraph(filepath.Join(t.TempDir(), "graph.json"), m.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	m.session.SetConversationGraph(graph)
	m.session.AddUser("what does this repository do?")
	events, err := m.session.Stream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}
	before := m.session.RawMessages()
	if len(before) != 2 {
		t.Fatalf("messages after one turn = %+v, want a prompt and an answer", before)
	}

	m.handleCommand("/fork")
	m.saveSession()

	if got := m.session.RawMessages(); !reflect.DeepEqual(got, before) {
		t.Errorf("messages after /fork = %+v, want %+v", got, before)
	}
	saved, err := session.Load(m.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if got := session.ToRuntimeMessages(saved.Messages); !reflect.DeepEqual(got, before) {
		t.Errorf("saved messages after /fork = %+v, want %+v", got, before)
	}
}
