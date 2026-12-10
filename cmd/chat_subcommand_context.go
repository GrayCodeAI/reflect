package cmd

import (
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine/project"
)

// contextSubcommand implements the /context slash command. It
// shows the current context, or initializes it (init), or shows
// the loaded project context files (show). Bare and show forms also list
// the instruction files (AGENTS.md/ZERO.md hierarchy) that were loaded.
type contextSubcommand struct{}

func (c *contextSubcommand) Name() string      { return "context" }
func (c *contextSubcommand) Aliases() []string { return nil }
func (c *contextSubcommand) Description() string {
	return "show or init the project context and loaded instruction files"
}
func (c *contextSubcommand) Usage() string { return "/context [init|show]" }
func (c *contextSubcommand) Handle(m *chatModel, args []string, text string) (tea.Model, tea.Cmd) {
	arg := strings.TrimSpace(strings.TrimPrefix(text, "/context"))
	if arg == "init" {
		cwd, _ := os.Getwd()
		pc := project.NewProjectContext(cwd)
		return m.startPromptCommand("/context init", pc.InitPrompt())
	}
	if arg == "show" {
		cwd, _ := os.Getwd()
		pc := project.NewProjectContext(cwd)
		content := pc.Load()
		inspector := instructionInspectorText(cwd)
		switch {
		case content == "":
			m.messages = append(m.messages, displayMsg{role: "system", content: inspector + "\n\nNo project context files found. Run /context init to generate."})
		default:
			m.messages = append(m.messages, displayMsg{role: "system", content: inspector + "\n\n" + content})
		}
		return m, nil
	}
	cwd, _ := os.Getwd()
	content := instructionInspectorText(cwd) + "\n\n" + reflectconfig.BuildContextWithDirs(addDirs)
	m.messages = append(m.messages, displayMsg{role: "system", content: content})
	return m, nil
}

// instructionInspectorText lists the instruction files loaded for dir
// (path, bytes, truncated/dropped flags) so users can see exactly what
// was injected.
func instructionInspectorText(dir string) string {
	return reflectconfig.FormatInstructionInspector(reflectconfig.LoadInstructionFilesFrom(dir))
}

func init() {
	subcommandRegistry.Register(&contextSubcommand{})
}
