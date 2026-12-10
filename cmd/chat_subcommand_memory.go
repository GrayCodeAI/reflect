package cmd

import (
	tea "charm.land/bubbletea/v2"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
)

// memorySubcommand implements the /memory slash command.
// It prints the loaded instruction files (AGENTS.md/ZERO.md hierarchy)
// with their labeled sections.
type memorySubcommand struct{}

func (m *memorySubcommand) Name() string      { return "memory" }
func (m *memorySubcommand) Aliases() []string { return nil }
func (m *memorySubcommand) Description() string {
	return "print project instructions (AGENTS.md/ZERO.md)"
}
func (m *memorySubcommand) Usage() string { return "" }
func (m *memorySubcommand) Handle(ml *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	md := reflectconfig.FormatInstructions(reflectconfig.LoadInstructionFiles())
	if md == "" {
		ml.messages = append(ml.messages, displayMsg{role: "system", content: "No AGENTS.md project instructions found."})
	} else {
		ml.messages = append(ml.messages, displayMsg{role: "system", content: md})
	}
	return ml, nil
}

func init() {
	subcommandRegistry.Register(&memorySubcommand{})
}
