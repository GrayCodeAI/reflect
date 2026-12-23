package cmd

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	configfeature "github.com/GrayCodeAI/reflect/internal/features/config"
)

// handleConfigCommand handles /config policy through the feature parser and
// keeps only persistence, session synchronization, and TUI transitions here.
func (m *chatModel) handleConfigCommand(parts []string, text string) (tea.Model, tea.Cmd) {
	command, err := configfeature.ParseCommand(parts)
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}

	switch command.Action {
	case configfeature.ActionProvider:
		scope, err := m.chooseProvider(command.Value)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Provider set to: %s\nModel: %s\n%s", m.session.Provider(), m.session.Model(), scope)})
		return m, nil

	case configfeature.ActionModel:
		scope, err := m.chooseModel(command.Value)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("Model switched to: %s (%s)\n%s", m.session.Model(), m.session.Provider(), scope)})
		return m, nil

	case configfeature.ActionKeys:
		m.messages = append(m.messages, displayMsg{role: "system", content: apiKeyConfigSummary()})
		return m, nil

	case configfeature.ActionRemoveKey:
		return m.openConfigRemoveKeyPanel()

	case configfeature.ActionGet:
		settings, err := loadEffectiveSettings()
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		value, ok := reflectconfig.SettingValue(settings, command.Key)
		if !ok {
			m.messages = append(m.messages, displayMsg{role: "error", content: fmt.Sprintf("Unsupported setting key %q", command.Key)})
			return m, nil
		}
		if strings.TrimSpace(value) == "" {
			value = "(empty)"
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: fmt.Sprintf("%s = %s", command.Key, value)})
		return m, nil

	case configfeature.ActionSet:
		if err := reflectconfig.SetGlobalSetting(command.Key, command.Value); err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: configfeature.UpdatedMessage(command.Key, command.Value)})
		return m, nil
	}

	settings, err := loadEffectiveSettings()
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	m.settings = settings
	next, teaCmd := m.openConfigPanel()
	*m = next
	return m, teaCmd
}
