package cmd

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
)

// modelSubcommand implements the /model slash command. It shows the
// model picker or sets the active model for the session.
type modelSubcommand struct{}

func (mo *modelSubcommand) Name() string      { return "model" }
func (mo *modelSubcommand) Aliases() []string { return nil }
func (mo *modelSubcommand) Description() string {
	return "browse models (t toggles Think) or set the active model"
}
func (mo *modelSubcommand) Usage() string { return "/model [model-name|set <model-name>]" }
func (mo *modelSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if len(args) == 0 {
		next, cmd := m.openConfigAtTab(configTabModels)
		*m = next
		return m, cmd
	}
	arg := strings.TrimSpace(strings.TrimPrefix(text, "/model"))
	arg = strings.TrimSpace(strings.TrimPrefix(arg, "set"))
	if arg == "" {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Usage: /model <model-name> or /model set <model-name>\nOpen /model with no args to browse; press t to toggle Think."})
		return m, nil
	}
	was, wasAt := m.session.Model(), m.session.Provider()
	scope, err := m.chooseModel(arg)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	model, provider := m.session.Model(), m.session.Provider()
	if model == was && provider == wasAt {
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Already using %s — no change.", model)})
		return m, nil
	}
	option, _ := lookupModelOption(provider, model)
	think := reflectconfig.FormatModelThinkingLabel(
		reflectconfig.ModelCapabilitySupportsThinking(option.Capabilities),
		reflectconfig.ThinkingPrefForModel(reflectconfig.LoadSettings(), model),
		provider,
	)
	m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf(
		"Model switched: %s → %s (%s, Think: %s)\nThe conversation goes on with it (%d messages). %s\nOpen /model and press t to toggle Think.",
		was, model, provider, think, len(m.session.RawMessages()), scope,
	)})
	return m, nil
}

func init() {
	subcommandRegistry.Register(&modelSubcommand{})
}
