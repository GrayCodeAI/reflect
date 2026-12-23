package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/session"
)

func TestChatGenerationForkEntrypoints(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "generations")
	oldResume, oldContinue, oldID, oldFork := resumeID, continueFlag, sessionIDFlag, forkSessionFlag
	t.Cleanup(func() {
		resumeID, continueFlag, sessionIDFlag, forkSessionFlag = oldResume, oldContinue, oldID, oldFork
	})

	m := newTestChatModel()
	m.sessionID = "normal-graph-session"
	graph, err := session.OpenConversationGraph(filepath.Join(t.TempDir(), "graph.json"), m.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	m.session.SetConversationGraph(graph)
	if err := m.session.SetWorkMode(engine.WorkModeReview); err != nil {
		t.Fatal(err)
	}
	m.session.RestoreSpend(session.Spend{SpentUSD: .5})
	m.session.AddUser("included prefix")
	m.session.AddAssistant("excluded tail")
	// Dispatch through the normal chat command with a graph mounted and
	// before the conversation's asynchronous autosave can supply the source.
	m.handleCommand("/fork 0")
	saved, err := session.List()
	if err != nil || len(saved) != 2 {
		t.Fatalf("slash fork left sessions %v, error %v, messages %+v", saved, err, m.messages)
	}
	var childID string
	for _, s := range saved {
		if s.ID != m.sessionID {
			childID = s.ID
		}
	}
	if len(m.messages) == 0 || !strings.Contains(m.messages[len(m.messages)-1].content, childID) {
		t.Fatal("slash command did not report its durable child ID")
	}
	short, err := session.Load(childID)
	if err != nil || len(short.Messages) != 1 || short.Messages[0].Content != "included prefix" || short.WorkMode != "review" {
		t.Fatalf("slash fork result: %+v %v", short, err)
	}

	resumeID, continueFlag, sessionIDFlag, forkSessionFlag = m.sessionID, false, "named-child", true
	live := engine.NewSession("test", "model", "system", nil)
	id, durable, lock, err := prepareSession(live)
	if err != nil || id != sessionIDFlag || durable.ID != id || len(live.RawMessages()) != 2 ||
		live.WorkMode() != engine.WorkModeReview || live.Spend().SpentUSD != .5 {
		t.Fatalf("named resume fork: id %s, record %+v, error %v", id, durable, err)
	}
	live.AddUser("child-only turn")
	childModel := newTestChatModel()
	childModel.session, childModel.sessionID, childModel.sessionLock = live, id, lock
	cmd := childModel.saveSessionCmd()
	if cmd == nil {
		t.Fatal("missing chat save")
	}
	if msg := cmd().(sessionSaveResultMsg); msg.err != nil {
		t.Fatal(msg.err)
	}
	named, err := session.Load(id)
	if err != nil || len(named.Messages) != 3 || named.WorkMode != "review" || named.SpentUSD != .5 || named.Name != durable.Name || !named.CreatedAt.Equal(durable.CreatedAt) {
		t.Fatalf("saved fork: %+v %v", named, err)
	}
	lock.Release()
	if _, _, _, err := prepareSession(live); err == nil {
		t.Fatal("overwrote an already used fork ID")
	}
	source, err := session.Load(m.sessionID)
	if err != nil || len(source.Messages) != 2 || source.Messages[1].Content != "excluded tail" {
		t.Fatalf("fork changed source: %+v %v", source, err)
	}
}
