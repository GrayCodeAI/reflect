package cmd

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// followUpSubcommand implements the /follow-up slash command, the TUI
// producer for the G09 follow-up lane (Session.FollowUp). While a run is
// active the text is queued for delivery after the run ends (never spliced
// mid-run like steering); while idle it behaves like a normal prompt and
// starts a run immediately. See queueFollowUpText for the
// REFLECT_QUEUE_MODES=0 legacy fallback.
type followUpSubcommand struct{}

func (f *followUpSubcommand) Name() string        { return "follow-up" }
func (f *followUpSubcommand) Aliases() []string   { return nil }
func (f *followUpSubcommand) Description() string { return "Run text after current turn; now if idle" }
func (f *followUpSubcommand) Usage() string       { return "/follow-up <text>" }

func (f *followUpSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	content, ok := parseFollowUpCommand(text)
	if !ok {
		// Defensive: the dispatcher only routes /follow-up here, but
		// fall back to the tokenised args rather than dropping text.
		content = strings.TrimSpace(strings.Join(args, " "))
	}
	if content == "" {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /follow-up <text> — queue a prompt to run after the current turn (or submit it now when idle)."})
		m.viewDirty = true
		m.updateViewportContent()
		return m, nil
	}
	if m.waiting {
		queued, legacy := m.queueFollowUpText(content)
		if queued {
			m.messages = append(m.messages, displayMsg{role: "system", content: followUpStatusMessage(content, legacy)})
		}
		m.viewDirty = true
		m.updateViewportContent()
		return m, nil
	}
	// Idle: behave like a normal prompt. Route through the regular submit
	// path (mentions, hints, session-ready checks) instead of queueing a
	// follow-up no running turn will ever drain.
	m.input.SetValue(content)
	m.input.CursorEnd()
	next, cmd := m.submitUserMessage()
	return next, cmd
}

// parseFollowUpCommand reports whether text is a /follow-up invocation and
// returns everything after the command name (internal spacing preserved).
// The match is case-insensitive, mirroring the dispatcher's command
// normalisation. Shared by the slash handler and the waiting-Enter
// intercept, which must recognise the command before steering would
// otherwise splice it into the live run.
func parseFollowUpCommand(text string) (content string, ok bool) {
	trimmed := strings.TrimSpace(text)
	fields := strings.Fields(trimmed)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "/follow-up") {
		return "", false
	}
	return strings.TrimSpace(trimmed[len(fields[0]):]), true
}

func init() {
	subcommandRegistry.Register(&followUpSubcommand{})
}
