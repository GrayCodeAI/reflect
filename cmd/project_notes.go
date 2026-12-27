package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/spf13/cobra"
)

const notesHelp = "notes [show | set <text> | clear]"

func manageNotes(dir string, args []string) (string, error) {
	if len(args) == 0 || (len(args) == 1 && args[0] == "show") {
		notes, err := engine.ProjectNotes(dir)
		if err != nil {
			return "", err
		}
		if notes == "" {
			return "No saved notes for this workspace. Use notes set <text> to supply context for future model requests.", nil
		}
		return "Project notes for " + dir + "\n" + notes, nil
	}
	if len(args) == 1 && args[0] == "clear" {
		if err := engine.ClearProjectNotes(dir); err != nil {
			return "", err
		}
		return "Cleared project notes for " + dir + ". Previous conversations are unchanged.", nil
	}
	if len(args) > 1 && args[0] == "set" {
		if err := engine.SetProjectNotes(dir, strings.Join(args[1:], " ")); err != nil {
			return "", err
		}
		return "Saved project notes for " + dir + ". Local sessions with project memory enabled include them in model requests.", nil
	}
	return "", errors.New("usage: " + notesHelp)
}

func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use:   notesHelp,
		Short: "View, replace or clear workspace notes included in future model requests",
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := os.Getwd()
			if err != nil {
				return err
			}
			result, err := manageNotes(dir, args)
			if err == nil {
				cmd.Println(sanitizeDisplay(result))
			}
			return err
		},
	})
	subcommandRegistry.Register(&delegatingCommand{
		name: "notes", description: "view or replace workspace notes shared with the model", usage: "/" + notesHelp,
		handler: func(m *chatModel, args []string, _ string) (tea.Model, tea.Cmd) {
			dir := m.session.WorkingDir()
			if dir == "" {
				dir, _ = os.Getwd()
			}
			result, err := manageNotes(dir, args)
			role := "system"
			if err != nil {
				role, result = "error", fmt.Sprintf("Project notes: %v", err)
			}
			m.messages = append(m.messages, displayMsg{role: role, content: result})
			return m, nil
		},
	})
}
