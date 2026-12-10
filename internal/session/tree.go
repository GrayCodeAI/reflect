package session

import (
	"fmt"
	"sort"
	"strings"
)

// Session-tree views over ConversationGraph (G10). The graph already
// tracks a single active head; these helpers give it the active-leaf
// vocabulary, leaf enumeration, per-branch one-line summaries, and a
// deterministic text tree that a `/tree` command can render verbatim.

// ActiveLeaf returns the node at the current head — the leaf the user is
// actively extending. It is Head under its tree name.
func (g *ConversationGraph) ActiveLeaf() (*ConversationNode, error) {
	return g.Head()
}

// Leaves lists every node with no children (branch tips), oldest first.
func (g *ConversationGraph) Leaves() ([]*ConversationNode, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	hasChild := make(map[string]bool, len(g.state.Nodes))
	for _, n := range g.state.Nodes {
		if n.ParentID != "" {
			hasChild[n.ParentID] = true
		}
	}
	var out []*ConversationNode
	for _, n := range g.state.Nodes {
		if !hasChild[n.ID] {
			out = append(out, cloneConversationNode(n))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// BranchSummary returns the deterministic one-line summary for a node:
// "<role>: <first line, truncated>", plus its fork origin and child count
// when it has either. Pure function of graph state.
func (g *ConversationGraph) BranchSummary(nodeID string) (string, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	node, ok := g.state.Nodes[nodeID]
	if !ok {
		return "", fmt.Errorf("conversation graph: node %q not found", nodeID)
	}
	children := 0
	for _, n := range g.state.Nodes {
		if n.ParentID == nodeID {
			children++
		}
	}
	return branchSummaryText(node, children), nil
}

// nodeBranchSummary is the summary recorded on a fork node at creation.
// It needs no graph access: role, first line, origin.
func nodeBranchSummary(node *ConversationNode) string {
	if node == nil {
		return ""
	}
	summary := nodeOneLine(node)
	if from := node.Metadata["forked_from"]; from != "" {
		summary += fmt.Sprintf(" (fork of %s)", shortNodeID(from))
	}
	return summary
}

func branchSummaryText(node *ConversationNode, children int) string {
	summary := nodeOneLine(node)
	if from := node.Metadata["forked_from"]; from != "" {
		summary += fmt.Sprintf(" (fork of %s)", shortNodeID(from))
	}
	if s := node.Metadata["branch_summary"]; s != "" && !strings.Contains(summary, s) {
		summary += " — " + s
	}
	if children == 1 {
		summary += " [1 branch]"
	} else if children > 1 {
		summary += fmt.Sprintf(" [%d branches]", children)
	}
	return summary
}

func nodeOneLine(node *ConversationNode) string {
	text := strings.TrimSpace(node.Content)
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = strings.TrimSpace(text[:i])
	}
	if text == "" {
		text = "(empty)"
	}
	return fmt.Sprintf("%s: %s", node.Role, previewText(text))
}

func shortNodeID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// RenderTree renders the whole conversation tree as indented text: roots
// first (oldest first), children oldest-first, the active head marked
// with " *". Deterministic for a given graph state, so `/tree` output is
// snapshot-testable. An empty graph renders as "(empty tree)".
func (g *ConversationGraph) RenderTree() (string, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if len(g.state.Nodes) == 0 {
		return "(empty tree)", nil
	}
	children := make(map[string][]*ConversationNode)
	var roots []*ConversationNode
	for _, n := range g.state.Nodes {
		if n.ParentID == "" {
			roots = append(roots, n)
		} else {
			children[n.ParentID] = append(children[n.ParentID], n)
		}
	}
	byAge := func(list []*ConversationNode) {
		sort.Slice(list, func(i, j int) bool {
			if list[i].CreatedAt.Equal(list[j].CreatedAt) {
				return list[i].ID < list[j].ID
			}
			return list[i].CreatedAt.Before(list[j].CreatedAt)
		})
	}
	byAge(roots)
	for _, list := range children {
		byAge(list)
	}

	var b strings.Builder
	seen := make(map[string]bool)
	var walk func(node *ConversationNode, depth int)
	walk = func(node *ConversationNode, depth int) {
		if seen[node.ID] {
			return // cycle guard: never loop on corrupt state
		}
		seen[node.ID] = true
		marker := "  "
		if node.ID == g.state.HeadID {
			marker = " *"
		}
		fmt.Fprintf(&b, "%s%s %s\n", strings.Repeat("  ", depth), marker, branchSummaryText(node, len(children[node.ID])))
		for _, child := range children[node.ID] {
			walk(child, depth+1)
		}
	}
	for _, root := range roots {
		walk(root, 0)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}
