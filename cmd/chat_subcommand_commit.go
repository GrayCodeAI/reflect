package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/hunkreview"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// commitSubcommand implements the Ship trio (P1-4): /commit commits the
// user's pre-existing dirty files first (separate commit, no trailer),
// then the agent's files with a `Reflect-Session: <id>` trailer.
// `/commit <message...>` supplies the agent commit message; without one a
// Conventional Commit message is generated from the agent diff (existing
// tool.GenerateCommitMessage / rule-based fallback). When hunk tracking
// has no agent files, /commit falls back to the historical model-prompt
// flow so non-tracked sessions keep working.
type commitSubcommand struct{}

func (c *commitSubcommand) Name() string      { return "commit" }
func (c *commitSubcommand) Aliases() []string { return nil }
func (c *commitSubcommand) Description() string {
	return "ship changes: user dirty files first, then agent commit with Reflect-Session trailer"
}

func (c *commitSubcommand) Usage() string {
	return "/commit [message...]"
}

func (c *commitSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	tr := shipTrackerForModel(m)
	if tr == nil || len(tr.AgentFiles()) == 0 {
		// No tracked agent patch set: preserve the historical flow.
		stat, _ := gitOutput("diff", "--stat")
		if strings.TrimSpace(stat) == "" {
			stat, _ = gitOutput("diff", "--cached", "--stat")
		}
		if strings.TrimSpace(stat) != "" {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Changes to commit:\n" + stat})
		}
		return m.startPromptCommand("/commit", "Review the changes I've made, then create a git commit with an appropriate commit message. Use git add for specific files and git commit.")
	}

	agentMsg := strings.TrimSpace(strings.Join(args, " "))
	if agentMsg == "" {
		agentMsg = agentCommitMessageForTracker(m, tr)
	}
	res, err := hunkreview.Ship(context.Background(), tr, hunkreview.ShipOptions{
		SessionID:    m.sessionID,
		AgentMessage: agentMsg,
	})
	if err != nil {
		if errors.Is(err, hunkreview.ErrNothingToShip) {
			m.messages = append(m.messages, displayMsg{role: "system", content: "Nothing to ship — working tree is clean."})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "error", content: "Ship failed: " + err.Error()})
		return m, nil
	}
	var b strings.Builder
	b.WriteString("Shipped.\n")
	if res.UserCommit != "" {
		fmt.Fprintf(&b, "  user commit (pre-existing dirty files first): %s [%s]\n", shortHash(res.UserCommit), strings.Join(res.UserFiles, ", "))
	}
	if res.AgentCommit != "" {
		fmt.Fprintf(&b, "  agent commit: %s [%s] (Reflect-Session: %s)\n", shortHash(res.AgentCommit), strings.Join(res.AgentFiles, ", "), shipSessionID(m, tr))
	}
	m.messages = append(m.messages, displayMsg{role: "system", content: strings.TrimSpace(b.String())})
	return m, nil
}

func init() {
	subcommandRegistry.Register(&commitSubcommand{})
}

// shipTrackerForModel returns the session hunk tracker, re-scoping it to
// the chat session ID when the chat session changed (/new, /resume).
func shipTrackerForModel(m *chatModel) *hunkreview.Tracker {
	if m == nil || m.session == nil {
		return nil
	}
	tr := m.session.HunkTracker()
	if tr == nil {
		return nil
	}
	if m.sessionID != "" && tr.SessionID() != m.sessionID {
		tr = hunkreview.NewTracker(tr.Root(), m.sessionID)
		m.session.SetHunkTracker(tr)
	}
	return tr
}

func shipSessionID(m *chatModel, tr *hunkreview.Tracker) string {
	if m != nil && m.sessionID != "" {
		return m.sessionID
	}
	if tr != nil {
		return tr.SessionID()
	}
	return ""
}

func shortHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

// agentCommitMessageForTracker generates a Conventional Commit message
// from the agent diff, reusing the existing generator (LLM when wired,
// deterministic rule-based fallback otherwise).
func agentCommitMessageForTracker(m *chatModel, tr *hunkreview.Tracker) string {
	hunks, err := tr.Hunks(context.Background())
	if err != nil || len(hunks) == 0 {
		return hunkreview.DefaultAgentShipMessage
	}
	var diff strings.Builder
	for _, h := range hunks {
		if diff.Len() > 8000 {
			break
		}
		diff.WriteString(h.Patch)
	}
	// GenerateCommitMessage uses the LLM seam when wired (ToolContext),
	// else the deterministic rule-based generator.
	if msg, err := tool.GenerateCommitMessage(context.Background(), diff.String(), ""); err == nil && strings.TrimSpace(msg) != "" {
		return msg
	}
	return hunkreview.DefaultAgentShipMessage
}

// persistShipAutoCommitSetting persists the /auto-ship toggle.
func persistShipAutoCommitSetting(value string) error {
	return reflectconfig.SetGlobalSetting("shipautocommit", value)
}
