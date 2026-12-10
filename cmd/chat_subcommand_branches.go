package cmd

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// branchesSubcommand implements the /branches slash command. It lists the
// conversation DAG's leaf branches (branch tips with no children), marking
// the active leaf — the head the user is currently extending — with " *".
// Summaries come from the session tree APIs (Leaves/ActiveLeaf/
// BranchSummary in internal/session/tree.go); /tree renders the full tree.
type branchesSubcommand struct{}

func (b *branchesSubcommand) Name() string      { return "branches" }
func (b *branchesSubcommand) Aliases() []string { return nil }
func (b *branchesSubcommand) Description() string {
	return "list conversation DAG branches (leaves, active marked)"
}
func (b *branchesSubcommand) Usage() string { return "" }
func (b *branchesSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if m.session == nil || m.session.Persistence() == nil || m.session.Persistence().Graph() == nil {
		m.messages = append(m.messages, displayMsg{role: "system", content: "No conversation branches (DAG not active)."})
		return m, nil
	}
	graph := m.session.Persistence().Graph()

	activeID := ""
	if leaf, err := graph.ActiveLeaf(); err == nil && leaf != nil {
		activeID = leaf.ID
	}

	leaves, err := graph.Leaves()
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	if len(leaves) == 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: "No conversation history."})
		return m, nil
	}

	var sb strings.Builder
	leafWord := "leaves"
	if len(leaves) == 1 {
		leafWord = "leaf"
	}
	fmt.Fprintf(&sb, "Branches (%d %s):", len(leaves), leafWord)
	for _, leaf := range leaves {
		marker := "  "
		if leaf.ID == activeID {
			marker = " *"
		}
		summary, sumErr := graph.BranchSummary(leaf.ID)
		if sumErr != nil || summary == "" {
			summary = leaf.Role + ": " + leaf.Content
		}
		fmt.Fprintf(&sb, "\n%s %s", marker, summary)
	}
	if activeID != "" {
		if summary, sumErr := graph.BranchSummary(activeID); sumErr == nil && summary != "" {
			fmt.Fprintf(&sb, "\nActive leaf: %s", summary)
		}
	}
	if headID := m.session.ConvoHead(); headID != "" {
		fmt.Fprintf(&sb, "\nCurrent head: %s", headID)
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: sb.String()})
	return m, nil
}

func init() {
	subcommandRegistry.Register(&branchesSubcommand{})
}
