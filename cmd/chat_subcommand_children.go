package cmd

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/session"
)

// childrenSubcommand implements the /children slash command:
//   - /children                  list child sessions of current session
//   - /children all              list all saved child sessions
//   - /children compare          compare worktree git status, ahead commits & diffs
//   - /children diff <id>        show full unified diff for a child worktree/branch
//   - /children merge <id> [strategy]  merge a child branch (merge|squash|ff)
//   - /children drop <id> [--force]    remove child worktree & branch safely
type childrenSubcommand struct{}

func (c *childrenSubcommand) Name() string      { return "children" }
func (c *childrenSubcommand) Aliases() []string { return nil }
func (c *childrenSubcommand) Description() string {
	return "list, compare, diff, merge, or drop durable child sessions and their worktrees"
}

func (c *childrenSubcommand) Usage() string {
	return "/children [all | compare | diff <id> | merge <id> [merge|squash|ff] | drop <id> [--force]]"
}

func (c *childrenSubcommand) Handle(m *chatModel, args []string, _ string) (tea.Model, tea.Cmd) {
	entries, err := session.List()
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Failed to list sessions: %v", err)})
		return m, nil
	}

	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}

	switch sub {
	case "all":
		return c.handleListAll(m, entries)
	case "compare":
		return c.handleCompare(m, entries)
	case "diff":
		return c.handleDiff(m, entries, args[1:])
	case "merge":
		return c.handleMerge(m, entries, args[1:])
	case "drop", "rm", "remove":
		return c.handleDrop(m, entries, args[1:])
	case "":
		return c.handleListTree(m, entries)
	default:
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: " + c.Usage()})
		return m, nil
	}
}

func (c *childrenSubcommand) activeParentID(m *chatModel) string {
	parentID := strings.TrimSpace(m.sessionID)
	if parentID == "" && m.session != nil {
		parentID = m.session.SessionID()
	}
	return parentID
}

func (c *childrenSubcommand) repoDir(m *chatModel) string {
	if m != nil && m.session != nil && strings.TrimSpace(m.session.WorkingDir()) != "" {
		return m.session.WorkingDir()
	}
	cwd, _ := os.Getwd()
	return cwd
}

func (c *childrenSubcommand) handleListAll(m *chatModel, entries []session.Entry) (tea.Model, tea.Cmd) {
	var allChildren []session.Entry
	for _, e := range entries {
		if e.ParentSessionID != "" {
			allChildren = append(allChildren, e)
		}
	}
	if len(allChildren) == 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: "No saved child sessions found."})
		return m, nil
	}
	sort.Slice(allChildren, func(i, j int) bool { return allChildren[i].UpdatedAt.After(allChildren[j].UpdatedAt) })
	var b strings.Builder
	fmt.Fprintf(&b, "All saved child sessions (%d):\n", len(allChildren))
	for _, e := range allChildren {
		writeChildEntryLine(&b, e, 0, true)
	}
	b.WriteString("\nUse `/resume <child-id>` to continue inside a child session, or `/children compare|diff|merge|drop`.")
	m.messages = append(m.messages, displayMsg{role: "system", content: b.String()})
	return m, nil
}

func (c *childrenSubcommand) handleListTree(m *chatModel, entries []session.Entry) (tea.Model, tea.Cmd) {
	parentID := c.activeParentID(m)
	if parentID == "" {
		m.messages = append(m.messages, displayMsg{role: "system", content: "No active session ID. Use `/children all` to list all saved child sessions."})
		return m, nil
	}
	byParent := groupChildrenByParent(entries)
	if len(byParent[parentID]) == 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("No child sessions for %s yet. Ask Reflect to spin off child sessions for independent work slices, or run `/children all`.", parentID)})
		return m, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Child sessions of %s:\n", parentID)
	seen := make(map[string]bool)
	var walk func(pid string, depth int)
	walk = func(pid string, depth int) {
		for _, child := range byParent[pid] {
			if seen[child.ID] {
				continue
			}
			seen[child.ID] = true
			writeChildEntryLine(&b, child, depth, false)
			walk(child.ID, depth+1)
		}
	}
	walk(parentID, 0)
	b.WriteString("\nUse `/resume <child-id>` to continue iterating, or `/children compare|diff|merge|drop`.")
	m.messages = append(m.messages, displayMsg{role: "system", content: b.String()})
	return m, nil
}

func (c *childrenSubcommand) handleCompare(m *chatModel, entries []session.Entry) (tea.Model, tea.Cmd) {
	children := c.collectActiveOrAllChildren(m, entries)
	if len(children) == 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: "No child sessions found to compare."})
		return m, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	repo := c.repoDir(m)

	var b strings.Builder
	fmt.Fprintf(&b, "Comparing %d child session(s):\n", len(children))
	for _, e := range children {
		label := childDisplayLabel(e)
		fmt.Fprintf(&b, "\n• %s — %s\n", e.ID, label)
		if e.CWD == "" {
			b.WriteString("  worktree: (none — ran in parent workspace)\n")
			continue
		}
		info, err := gitworktree.Inspect(ctx, repo, e.CWD, "")
		if err != nil {
			fmt.Fprintf(&b, "  worktree inspect error: %v\n", err)
			continue
		}
		if !info.Exists {
			fmt.Fprintf(&b, "  worktree: %s (removed)\n", e.CWD)
			continue
		}
		conflictNote := "clean merge"
		if info.HasConflicts {
			conflictNote = fmt.Sprintf("CONFLICTS (%d)", len(info.ConflictFiles))
		}
		fmt.Fprintf(&b, "  branch: %s | ahead of %s: %d commit(s) | dirty files: %d | %s\n",
			info.Branch, info.BaseBranch, info.CommitsAhead, len(info.DirtyFiles), conflictNote)
		if info.StatSummary != "" {
			for _, line := range strings.Split(info.StatSummary, "\n") {
				fmt.Fprintf(&b, "    %s\n", line)
			}
		}
	}
	b.WriteString("\nNext: `/children diff <id>`, `/children merge <id> [merge|squash|ff]`, or `/children drop <id>`.")
	m.messages = append(m.messages, displayMsg{role: "system", content: strings.TrimSpace(b.String())})
	return m, nil
}

func (c *childrenSubcommand) handleDiff(m *chatModel, entries []session.Entry, args []string) (tea.Model, tea.Cmd) {
	if len(args) < 1 {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /children diff <child-id>"})
		return m, nil
	}
	target, err := resolveChildEntry(entries, args[0])
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	if target.CWD == "" {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Child session %s has no isolated worktree directory.", target.ID)})
		return m, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	diffText, err := gitworktree.Diff(ctx, c.repoDir(m), target.CWD, "")
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Diff for child %s (%s):\n\n%s", target.ID, target.CWD, diffText)})
	return m, nil
}

func (c *childrenSubcommand) handleMerge(m *chatModel, entries []session.Entry, args []string) (tea.Model, tea.Cmd) {
	if len(args) < 1 {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /children merge <child-id> [merge|squash|ff]"})
		return m, nil
	}
	target, err := resolveChildEntry(entries, args[0])
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	if target.CWD == "" {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Child session %s has no isolated worktree branch to merge.", target.ID)})
		return m, nil
	}
	strategy := "merge"
	if len(args) >= 2 {
		strategy = args[1]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	repo := c.repoDir(m)
	info, err := gitworktree.Inspect(ctx, repo, target.CWD, "")
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	if !info.Exists {
		m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Worktree %s no longer exists.", target.CWD)})
		return m, nil
	}
	summary, err := gitworktree.Merge(ctx, repo, target.CWD, info.Branch, strategy)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Merged child %s (branch %s):\n%s\nRun `/children drop %s` when ready to clean up its worktree and branch.", target.ID, info.Branch, summary, target.ID)})
	return m, nil
}

func (c *childrenSubcommand) handleDrop(m *chatModel, entries []session.Entry, args []string) (tea.Model, tea.Cmd) {
	if len(args) < 1 {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /children drop <child-id> [--force]"})
		return m, nil
	}
	force := false
	for _, a := range args[1:] {
		if a == "--force" || a == "-f" {
			force = true
		}
	}
	target, err := resolveChildEntry(entries, args[0])
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	if target.CWD == "" {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Child session %s has no worktree directory to remove.", target.ID)})
		return m, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	repo := c.repoDir(m)
	info, err := gitworktree.Inspect(ctx, repo, target.CWD, "")
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	if err := gitworktree.RemoveWorktreeAndBranch(ctx, repo, target.CWD, info.Branch, force); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Removed worktree and branch for child %s (transcript preserved).", target.ID)})
	return m, nil
}

func (c *childrenSubcommand) collectActiveOrAllChildren(m *chatModel, entries []session.Entry) []session.Entry {
	parentID := c.activeParentID(m)
	var out []session.Entry
	for _, e := range entries {
		if e.ParentSessionID == "" {
			continue
		}
		if parentID == "" || e.ParentSessionID == parentID {
			out = append(out, e)
		}
	}
	if len(out) == 0 && parentID != "" {
		for _, e := range entries {
			if e.ParentSessionID != "" {
				out = append(out, e)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.Before(out[j].UpdatedAt) })
	return out
}

func groupChildrenByParent(entries []session.Entry) map[string][]session.Entry {
	byParent := make(map[string][]session.Entry)
	for _, e := range entries {
		if e.ParentSessionID != "" {
			byParent[e.ParentSessionID] = append(byParent[e.ParentSessionID], e)
		}
	}
	for k := range byParent {
		sort.Slice(byParent[k], func(i, j int) bool {
			return byParent[k][i].UpdatedAt.Before(byParent[k][j].UpdatedAt)
		})
	}
	return byParent
}

func resolveChildEntry(entries []session.Entry, query string) (session.Entry, error) {
	query = strings.TrimSpace(query)
	var prefixMatches []session.Entry
	for _, e := range entries {
		if e.ID == query {
			return e, nil
		}
		if e.ParentSessionID != "" && len(query) >= 4 && strings.HasPrefix(e.ID, query) {
			prefixMatches = append(prefixMatches, e)
		}
	}
	if len(prefixMatches) == 1 {
		return prefixMatches[0], nil
	}
	if len(prefixMatches) > 1 {
		return session.Entry{}, fmt.Errorf("ambiguous child ID prefix %q (%d matches)", query, len(prefixMatches))
	}
	return session.Entry{}, fmt.Errorf("child session %q not found", query)
}

func childDisplayLabel(e session.Entry) string {
	label := strings.TrimSpace(e.Name)
	if label == "" {
		label = strings.TrimSpace(e.Preview)
	}
	if label == "" {
		label = "(unnamed)"
	}
	if full, err := session.Load(e.ID); err == nil && full != nil && full.BranchSummary != "" {
		label = full.BranchSummary
	}
	return label
}

func writeChildEntryLine(b *strings.Builder, e session.Entry, depth int, includeParent bool) {
	indent := strings.Repeat("  ", depth)
	label := childDisplayLabel(e)
	extra := ""
	if full, err := session.Load(e.ID); err == nil && full != nil {
		extra = fmt.Sprintf(" (%d msgs)", len(full.Messages))
	}
	fmt.Fprintf(b, "%s↳ %s — %s%s\n", indent, e.ID, label, extra)
	if includeParent && e.ParentSessionID != "" {
		fmt.Fprintf(b, "%s    parent: %s\n", indent, e.ParentSessionID)
	}
	if e.CWD != "" {
		fmt.Fprintf(b, "%s    dir: %s\n", indent, e.CWD)
	}
}

func init() { subcommandRegistry.Register(&childrenSubcommand{}) }
