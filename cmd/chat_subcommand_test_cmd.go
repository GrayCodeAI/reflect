package cmd

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// testSubcommand implements the /test slash command. It runs
// `go test ./...` by default (or whatever command follows
// /test), with a destructive/suspicious safety check. Failures
// are added to the conversation as a user message asking the
// model to fix them.
type testSubcommand struct{}

func (t *testSubcommand) Name() string        { return "test" }
func (t *testSubcommand) Aliases() []string   { return nil }
func (t *testSubcommand) Description() string { return "run tests, add failures to context" }
func (t *testSubcommand) Usage() string       { return "/test [command]" }
func (t *testSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	cmdStr := "go test ./..."
	if len(args) >= 1 {
		cmdStr = strings.TrimSpace(strings.TrimPrefix(text, "/test"))
	}
	return m.startShell("test", cmdStr)
}

func init() {
	subcommandRegistry.Register(&testSubcommand{})
}
