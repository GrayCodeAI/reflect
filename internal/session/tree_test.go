package session

import (
	"path/filepath"
	"strings"
	"testing"
)

// G10 session-tree tests: active leaf, leaves, branch summaries, and the
// deterministic tree rendering behind /tree.

func openTestGraph(t *testing.T) *ConversationGraph {
	t.Helper()
	g, err := OpenConversationGraph(filepath.Join(t.TempDir(), "graph.json"), "tree-sess")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestConversationGraphActiveLeafAndLeaves(t *testing.T) {
	g := openTestGraph(t)
	root, err := g.Append("", "user", "hello")
	if err != nil {
		t.Fatal(err)
	}
	answer, err := g.Append(root.ID, "assistant", "answer")
	if err != nil {
		t.Fatal(err)
	}
	alt, err := g.Fork(answer.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Fork makes the clone the active leaf/head.
	leaf, err := g.ActiveLeaf()
	if err != nil || leaf.ID != alt.ID {
		t.Fatalf("ActiveLeaf = %+v, %v; want fork %s", leaf, err, alt.ID)
	}
	leaves, err := g.Leaves()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, l := range leaves {
		ids[l.ID] = true
	}
	// answer is still a leaf (the fork is its sibling-clone, not its child);
	// alt is a leaf; root has children so it is not.
	if !ids[answer.ID] || !ids[alt.ID] || ids[root.ID] || len(leaves) != 2 {
		t.Fatalf("Leaves = %v ids %v", leaves, ids)
	}
	// Switching head moves the active leaf.
	if err := g.SetHead(answer.ID); err != nil {
		t.Fatal(err)
	}
	leaf, _ = g.ActiveLeaf()
	if leaf.ID != answer.ID {
		t.Fatalf("after SetHead ActiveLeaf = %s, want %s", leaf.ID, answer.ID)
	}
}

func TestConversationGraphForkRecordsBranchSummary(t *testing.T) {
	g := openTestGraph(t)
	root, err := g.Append("", "user", "plan the migration")
	if err != nil {
		t.Fatal(err)
	}
	fork, err := g.Fork(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fork.Metadata["forked_from"] != root.ID {
		t.Fatalf("forked_from = %q", fork.Metadata["forked_from"])
	}
	if !strings.Contains(fork.Metadata["branch_summary"], "plan the migration") {
		t.Fatalf("branch_summary = %q", fork.Metadata["branch_summary"])
	}
	summary, err := g.BranchSummary(fork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "fork of "+shortNodeID(root.ID)) {
		t.Fatalf("BranchSummary = %q", summary)
	}
}

func TestConversationGraphRenderTreeMarksActiveLeaf(t *testing.T) {
	g := openTestGraph(t)
	root, err := g.Append("", "user", "root question")
	if err != nil {
		t.Fatal(err)
	}
	a, err := g.Append(root.ID, "assistant", "branch a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.Fork(a.ID) // active head now b
	if err != nil {
		t.Fatal(err)
	}
	tree, err := g.RenderTree()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(tree, "\n")
	if len(lines) != 3 {
		t.Fatalf("tree lines = %d:\n%s", len(lines), tree)
	}
	if !strings.Contains(lines[0], "root question") {
		t.Fatalf("root line = %q", lines[0])
	}
	// The fork (active) line carries the " *" marker; the original does not.
	foundActive := false
	for _, line := range lines {
		if strings.Contains(line, " *") && strings.Contains(line, "branch a") {
			foundActive = true
		}
	}
	if !foundActive {
		t.Fatalf("no active marker on fork line:\n%s", tree)
	}
	_ = b
	// Deterministic: same state, same rendering.
	again, err := g.RenderTree()
	if err != nil || again != tree {
		t.Fatalf("RenderTree not deterministic: %q vs %q (%v)", again, tree, err)
	}
}

func TestConversationGraphRenderTreeEmpty(t *testing.T) {
	g := openTestGraph(t)
	tree, err := g.RenderTree()
	if err != nil || tree != "(empty tree)" {
		t.Fatalf("empty tree = %q, %v", tree, err)
	}
	if _, err := g.ActiveLeaf(); err == nil {
		t.Fatal("empty graph must have no active leaf")
	}
}
