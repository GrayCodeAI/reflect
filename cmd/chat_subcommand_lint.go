package cmd

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// lintSubcommand implements the /lint slash command. It runs
// `golangci-lint run ./...` by default (or whatever command
// follows /lint), with a destructive/suspicious safety check.
// Failure output is added to the conversation as a user
// message asking the model to fix the issues.
type lintSubcommand struct{}

func (l *lintSubcommand) Name() string        { return "lint" }
func (l *lintSubcommand) Aliases() []string   { return nil }
func (l *lintSubcommand) Description() string { return "run linter, add issues to context" }
func (l *lintSubcommand) Usage() string       { return "/lint [command]" }
func (l *lintSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	cmdStr := "golangci-lint run ./..."
	if len(args) >= 1 {
		cmdStr = strings.TrimSpace(strings.TrimPrefix(text, "/lint"))
	}
	return m.startShell("lint", cmdStr)
}

func init() {
	subcommandRegistry.Register(&lintSubcommand{})
}
