package cmd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/session"
)

// G10 /tree and /clone host wiring (see docs/plans/top20-followup-session-ux.md):
// /tree renders the conversation graph with the active leaf marked, /clone
// copies the whole session under a new ID with parent linkage, and the
// stream-done host path drains typed follow-ups queued for run end (G09).

func TestTreeAndCloneCommandsRegistered(t *testing.T) {
	for _, name := range []string{"tree", "clone"} {
		cmd, ok := subcommandRegistry.Lookup(name)
		if !ok {
			t.Fatalf("/%s not registered in subcommandRegistry", name)
		}
		if cmd.Name() != name {
			t.Errorf("Name = %q, want %q", cmd.Name(), name)
		}
		if cmd.Description() == "" {
			t.Errorf("/%s description is empty", name)
		}
	}
}

func TestTreeCommandRendersActiveLeaf(t *testing.T) {
	m := newTestChatModel()
	graph, err := session.OpenConversationGraph(filepath.Join(t.TempDir(), "graph.json"), m.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	root, err := graph.Append("", "user", "root question")
	if err != nil {
		t.Fatal(err)
	}
	answer, err := graph.Append(root.ID, "assistant", "branch a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := graph.Fork(answer.ID); err != nil { // fork becomes the active leaf/head
		t.Fatal(err)
	}
	m.session.SetConversationGraph(graph)

	m.handleCommand("/tree")

	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "root question") || !strings.Contains(got, "branch a") {
		t.Fatalf("/tree output missing nodes:\n%s", got)
	}
	// Exactly one line carries the active marker, and the active leaf is
	// also named explicitly after the tree.
	marked := 0
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, " *") {
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("/tree active markers = %d, want 1:\n%s", marked, got)
	}
	if !strings.Contains(got, "Active leaf:") || !strings.Contains(got, "branch a") {
		t.Fatalf("/tree output missing active-leaf line:\n%s", got)
	}
}

func TestTreeCommandWithoutGraphOrNodes(t *testing.T) {
	// No DAG attached: informational system message, not an error.
	m := newTestChatModel()
	m.handleCommand("/tree")
	if got := lastSystemMessage(m.messages); !strings.Contains(got, "No conversation tree") {
		t.Fatalf("/tree without graph = %q", got)
	}

	// DAG attached but empty: RenderTree's empty rendering, no active leaf.
	m2 := newTestChatModel()
	graph, err := session.OpenConversationGraph(filepath.Join(t.TempDir(), "graph.json"), m2.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	m2.session.SetConversationGraph(graph)
	m2.handleCommand("/tree")
	got := lastSystemMessage(m2.messages)
	if !strings.Contains(got, "(empty tree)") || strings.Contains(got, "Active leaf:") {
		t.Fatalf("/tree on empty graph = %q", got)
	}
}

func TestCloneCommandCreatesSessionWithParentLinkage(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "")

	m := newTestChatModel()
	m.sessionID = "tree-clone-source"
	m.session.AddUser("clone me please")
	// Deliberately unsaved: /clone persists the live session first, then
	// CloneSession loads it from disk.
	m.handleCommand("/clone tree-clone-dest")

	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "tree-clone-dest") || !strings.Contains(got, "Parent: tree-clone-source") {
		t.Fatalf("/clone report = %q", got)
	}
	if m.sessionID != "tree-clone-source" {
		t.Fatalf("/clone switched the live session to %q, want it to stay on the source", m.sessionID)
	}
	clone, err := session.Load("tree-clone-dest")
	if err != nil {
		t.Fatalf("Load clone: %v", err)
	}
	if clone.ParentSessionID != "tree-clone-source" {
		t.Fatalf("clone ParentSessionID = %q, want tree-clone-source", clone.ParentSessionID)
	}
	if !strings.Contains(clone.BranchSummary, "clone of tree-clone-source") {
		t.Fatalf("clone BranchSummary = %q", clone.BranchSummary)
	}
	found := false
	for _, msg := range clone.Messages {
		if msg.Content == "clone me please" {
			found = true
		}
	}
	if !found {
		t.Fatalf("clone messages = %+v, want the source turn", clone.Messages)
	}
	src, err := session.Load("tree-clone-source")
	if err != nil {
		t.Fatalf("Load source: %v", err)
	}
	if src.ParentSessionID != "" {
		t.Fatalf("source mutated: ParentSessionID = %q", src.ParentSessionID)
	}
}

func TestCloneCommandGeneratesIDWhenOmitted(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "")

	m := newTestChatModel()
	m.sessionID = "clone-gen-source"
	m.session.AddUser("copy me")
	m.handleCommand("/clone")

	entries, err := session.List()
	if err != nil {
		t.Fatal(err)
	}
	var cloneID string
	for _, e := range entries {
		if e.ID != m.sessionID {
			cloneID = e.ID
		}
	}
	if cloneID == "" {
		t.Fatalf("/clone without an ID created no new session; entries = %+v, messages = %+v", entries, m.messages)
	}
	clone, err := session.Load(cloneID)
	if err != nil {
		t.Fatal(err)
	}
	if clone.ParentSessionID != "clone-gen-source" {
		t.Fatalf("generated clone ParentSessionID = %q", clone.ParentSessionID)
	}
}

func TestCloneCommandErrors(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "")

	setup := func(t *testing.T) *chatModel {
		t.Helper()
		m := newTestChatModel()
		m.sessionID = "clone-err-source"
		m.session.AddUser("present")
		return m
	}
	lastError := func(msgs []displayMsg) string {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].role == "error" {
				return msgs[i].content
			}
		}
		return ""
	}

	t.Run("too many args", func(t *testing.T) {
		m := setup(t)
		m.handleCommand("/clone one two")
		if got := lastError(m.messages); !strings.Contains(got, "Usage: /clone") {
			t.Fatalf("error = %q, want usage", got)
		}
	})
	t.Run("destination is source", func(t *testing.T) {
		m := setup(t)
		m.handleCommand("/clone clone-err-source")
		if got := lastError(m.messages); !strings.Contains(got, "must differ") {
			t.Fatalf("error = %q, want destination-differs error", got)
		}
	})
	t.Run("invalid destination id", func(t *testing.T) {
		m := setup(t)
		m.handleCommand("/clone bad/id")
		if got := lastError(m.messages); !strings.Contains(got, "invalid character") {
			t.Fatalf("error = %q, want invalid-character error", got)
		}
	})
	t.Run("unsaved empty session", func(t *testing.T) {
		m := newTestChatModel()
		m.sessionID = "clone-never-saved"
		m.handleCommand("/clone clone-never-dest")
		if got := lastError(m.messages); !strings.Contains(got, "clone") {
			t.Fatalf("error = %q, want clone load error", got)
		}
		if _, err := session.Load("clone-never-dest"); err == nil {
			t.Fatal("failed clone must not create a destination session")
		}
	})
}

// TestStreamDoneDrainsFollowUpsAtRunEnd pins the G09 host seam: follow-ups
// queued via Session.FollowUp are held mid-run and delivered as deferred
// turns when the run ends, exactly once each.
func TestStreamDoneDrainsFollowUpsAtRunEnd(t *testing.T) {
	isolateSteeringTestState(t)

	m := newTestChatModel()
	m.waiting = true
	m.session.FollowUp("also run the linter")
	m.session.FollowUp("and summarize")

	result, _ := m.Update(streamDoneMsg{})
	m = requireChatModel(t, result)

	if !m.waiting {
		t.Fatal("first drained follow-up should auto-start the next turn")
	}
	if got := lastMessageByRole(m.messages, "user"); got != "also run the linter" {
		t.Fatalf("last user message = %q, want %q", got, "also run the linter")
	}
	if len(m.messageQueue) != 1 || m.messageQueue[0] != "and summarize" {
		t.Fatalf("remaining deferred queue = %v, want [and summarize]", m.messageQueue)
	}
	if again := m.session.DrainFollowUps(); len(again) != 0 {
		t.Fatalf("follow-ups delivered twice: second drain = %v", again)
	}
	if sq := m.session.Persistence().Steering(); sq != nil && sq.HasPending() {
		t.Fatal("follow-up steering-lane copies must be dropped at run end")
	}
}

// TestStreamDoneFollowUpAndSteeringDeliveredOnce covers the ordering
// contract: the typed follow-up drain runs before the steering reclaim, so
// a follow-up recorded on both lanes is delivered once and not duplicated
// by the reclaim's drain-all.
func TestStreamDoneFollowUpAndSteeringDeliveredOnce(t *testing.T) {
	isolateSteeringTestState(t)

	m := newTestChatModel()
	m.waiting = true
	m.session.FollowUp("follow up please")
	if !m.steerActiveRun("steer guidance") {
		t.Fatal("steering enqueue failed")
	}

	result, _ := m.Update(streamDoneMsg{})
	m = requireChatModel(t, result)

	if got := lastMessageByRole(m.messages, "user"); got != "follow up please" {
		t.Fatalf("last user message = %q, want the follow-up first", got)
	}
	if len(m.messageQueue) != 1 || m.messageQueue[0] != "steer guidance" {
		t.Fatalf("deferred queue = %v, want [steer guidance] (follow-up exactly once)", m.messageQueue)
	}
}

// TestStreamErrorQueuesFollowUpsWithoutAutoSubmit: on the error path the
// follow-ups move to the deferred queue like reclaimed steering — held for
// the next completed turn, not auto-started.
func TestStreamErrorQueuesFollowUpsWithoutAutoSubmit(t *testing.T) {
	isolateSteeringTestState(t)

	m := newTestChatModel()
	m.waiting = true
	m.session.FollowUp("after the failure")

	result, _ := m.Update(streamErrMsg{err: errors.New("boom")})
	m = requireChatModel(t, result)

	if m.waiting {
		t.Fatal("error path must not auto-start a turn from queued follow-ups")
	}
	if len(m.messageQueue) != 1 || m.messageQueue[0] != "after the failure" {
		t.Fatalf("deferred queue = %v, want [after the failure]", m.messageQueue)
	}
	if again := m.session.DrainFollowUps(); len(again) != 0 {
		t.Fatalf("follow-ups delivered twice: second drain = %v", again)
	}
}

// TestStreamDoneFollowUpsLegacyGateOff: with REFLECT_QUEUE_MODES=0 the typed
// host drain is skipped and the legacy reclaim drain-all still surfaces the
// steering-lane follow-up exactly once.
func TestStreamDoneFollowUpsLegacyGateOff(t *testing.T) {
	isolateSteeringTestState(t)
	t.Setenv("REFLECT_QUEUE_MODES", "0")

	m := newTestChatModel()
	m.waiting = true
	m.session.FollowUp("legacy follow-up")

	result, _ := m.Update(streamDoneMsg{})
	m = requireChatModel(t, result)

	if got := lastMessageByRole(m.messages, "user"); got != "legacy follow-up" {
		t.Fatalf("last user message = %q, want legacy follow-up via reclaim", got)
	}
	if len(m.messageQueue) != 0 {
		t.Fatalf("deferred queue = %v, want empty (delivered once, no duplicate)", m.messageQueue)
	}
}
