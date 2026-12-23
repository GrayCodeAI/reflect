package cmd

import (
	tea "charm.land/bubbletea/v2"
)

// refactorSubcommand implements the /refactor slash command. It
// delegates to m.handleRefactorCommand (a chatModel method that
// owns the per-argument parsing for refactor sub-actions).
type refactorSubcommand struct{}

func (r *refactorSubcommand) Name() string      { return "refactor" }
func (r *refactorSubcommand) Aliases() []string { return nil }
func (r *refactorSubcommand) Description() string {
	return "clean up the code of the project, or of one folder or file"
}
func (r *refactorSubcommand) Usage() string { return "/refactor [path]" }
func (r *refactorSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	return m.handleRefactorCommand(append([]string{"/refactor"}, args...), text)
}

func init() {
	subcommandRegistry.Register(&refactorSubcommand{})
}
