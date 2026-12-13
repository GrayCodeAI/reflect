package cmd

import (
	"fmt"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/hunkreview"
)

// hunksSubcommand implements /hunks: opens the P1-4 hunk picker over the
// current turn's agent patch set (see HunkPicker for keys).
type hunksSubcommand struct{}

func (h *hunksSubcommand) Name() string      { return "hunks" }
func (h *hunksSubcommand) Aliases() []string { return []string{"review-hunks"} }
func (h *hunksSubcommand) Description() string {
	return "review agent hunks this turn (accept/reject per hunk, R rejects all and restores the turn baseline)"
}
func (h *hunksSubcommand) Usage() string { return "/hunks" }
func (h *hunksSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if m.session == nil || m.session.HunkTracker() == nil {
		m.messages = append(m.messages, displayMsg{role: "system", content: "Hunk tracking is not enabled for this session.\n" + hunkreview.BlindSpotNotice})
		return m, nil
	}
	// A stale tracker from a previous turn/session is replaced when the
	// session ID changes (e.g. after /new or /resume).
	tr := m.session.HunkTracker()
	if m.sessionID != "" && tr.SessionID() != m.sessionID {
		tr = hunkreview.NewTracker(tr.Root(), m.sessionID)
		m.session.SetHunkTracker(tr)
	}
	if m.hunkPicker == nil {
		m.hunkPicker = NewHunkPicker(tr)
	} else {
		m.hunkPicker.tracker = tr
	}
	if err := m.hunkPicker.Open(); err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	if len(m.hunkPicker.hunks) == 0 {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("No agent hunks this turn.\n%s", hunkreview.BlindSpotNotice)})
		m.hunkPicker.Close()
		return m, nil
	}
	m.viewDirty = true
	m.updateViewportContent()
	return m, nil
}

// autoShipSubcommand implements /auto-ship [on|off|status]: the P1-4
// opt-in for shipping at successful turn end. Default off; persisted via
// the ship_auto_commit setting.
type autoShipSubcommand struct{}

func (a *autoShipSubcommand) Name() string      { return "auto-ship" }
func (a *autoShipSubcommand) Aliases() []string { return nil }
func (a *autoShipSubcommand) Description() string {
	return "auto-ship agent changes at turn end (dirty-user commit first): on|off|status"
}
func (a *autoShipSubcommand) Usage() string { return "/auto-ship [on|off|status]" }
func (a *autoShipSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if m.session == nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "No session"})
		return m, nil
	}
	action := "status"
	if len(args) > 0 {
		action = args[0]
	}
	switch action {
	case "status", "show", "":
		state := "off"
		if m.session.ShipAutoCommit() {
			state = "on"
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf(
			"Auto-ship: %s\nWhen on, each successful turn commits your pre-existing dirty files first (separate commit), then agent files with a Reflect-Session trailer.\nManual ship is always available via /commit.",
			state,
		)})
	case "on", "enable", "true", "1":
		m.session.SetShipAutoCommit(true)
		_ = persistShipAutoCommitSetting("true")
		m.messages = append(m.messages, displayMsg{role: "system", content: "Auto-ship → on (persisted as ship_auto_commit)"})
	case "off", "disable", "false", "0":
		m.session.SetShipAutoCommit(false)
		_ = persistShipAutoCommitSetting("false")
		m.messages = append(m.messages, displayMsg{role: "system", content: "Auto-ship → off"})
	default:
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /auto-ship [on|off|status]"})
	}
	return m, nil
}

func init() {
	subcommandRegistry.Register(&hunksSubcommand{})
	subcommandRegistry.Register(&autoShipSubcommand{})
}
