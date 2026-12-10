package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/session"
)

// /branches renders the DAG's leaf branches via Leaves()/ActiveLeaf()/
// BranchSummary(), marking exactly the active leaf with " *".

func TestBranchesCommandRegistered(t *testing.T) {
	cmd, ok := subcommandRegistry.Lookup("branches")
	if !ok {
		t.Fatal("/branches not registered in subcommandRegistry")
	}
	if cmd.Name() != "branches" || cmd.Description() == "" {
		t.Fatalf("Name = %q, Description = %q", cmd.Name(), cmd.Description())
	}
}

func TestBranchesCommandMarksLeavesAndActiveLeaf(t *testing.T) {
	m := newTestChatModel()
	graph, err := session.OpenConversationGraph(filepath.Join(t.TempDir(), "graph.json"), m.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	root, err := graph.Append("", "user", "root question")
	if err != nil {
		t.Fatal(err)
	}
	branchA, err := graph.Append(root.ID, "assistant", "branch a answer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := graph.Append(root.ID, "assistant", "branch b answer"); err != nil {
		t.Fatal(err)
	}
	if err := graph.SetHead(branchA.ID); err != nil {
		t.Fatal(err)
	}
	m.session.SetConversationGraph(graph)

	m.handleCommand("/branches")

	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "Branches (2 leaves)") {
		t.Fatalf("/branches must report 2 leaves:\n%s", got)
	}
	if !strings.Contains(got, "branch a answer") || !strings.Contains(got, "branch b answer") {
		t.Fatalf("/branches missing leaf summaries:\n%s", got)
	}
	marked := 0
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, " *") {
			marked++
			if !strings.Contains(line, "branch a answer") {
				t.Fatalf("active marker on wrong leaf:\n%s", got)
			}
		}
	}
	if marked != 1 {
		t.Fatalf("/branches active markers = %d, want 1:\n%s", marked, got)
	}
	if !strings.Contains(got, "Active leaf:") || !strings.Contains(got, "branch a answer") {
		t.Fatalf("/branches missing active-leaf line:\n%s", got)
	}
	if !strings.Contains(got, "Current head: "+branchA.ID) {
		t.Fatalf("/branches missing current head line:\n%s", got)
	}
}

func TestBranchesCommandWithoutGraphOrNodes(t *testing.T) {
	m := newTestChatModel()
	m.handleCommand("/branches")
	if got := lastSystemMessage(m.messages); !strings.Contains(got, "No conversation branches (DAG not active)") {
		t.Fatalf("/branches without graph = %q", got)
	}

	m2 := newTestChatModel()
	graph, err := session.OpenConversationGraph(filepath.Join(t.TempDir(), "graph.json"), m2.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	m2.session.SetConversationGraph(graph)
	m2.handleCommand("/branches")
	got := lastSystemMessage(m2.messages)
	if !strings.Contains(got, "No conversation history.") || strings.Contains(got, "Active leaf:") {
		t.Fatalf("/branches on empty graph = %q", got)
	}
}
