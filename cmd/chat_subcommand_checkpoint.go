package cmd

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine"
)

// checkpointSubcommand implements the /checkpoint slash command.
// Save local files by default. The progress prompt remains available explicitly.
type checkpointSubcommand struct{}

func (c *checkpointSubcommand) Name() string      { return "checkpoint" }
func (c *checkpointSubcommand) Aliases() []string { return nil }
func (c *checkpointSubcommand) Description() string {
	return "save a local file snapshot or ask for a progress summary"
}
func (c *checkpointSubcommand) Usage() string { return "/checkpoint [label|progress]" }
func (c *checkpointSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	if len(args) != 1 || args[0] != "progress" {
		return m.handleSnapshot("/snapshot create " + strings.Join(args, " "))
	}
	return m.startPromptCommand("/checkpoint", engine.CheckpointPrompts(engine.CheckpointOrientation, nil))
}

func init() {
	subcommandRegistry.Register(&checkpointSubcommand{})
}
