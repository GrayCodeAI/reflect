package cmd

import (
	"fmt"
	"os"
	"slices"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/spf13/cobra"
)

// Register routes before Cobra resolves argv. The first provider supplies the
// default binding for a new command. Additional providers can replace it by ID.
func registerHarnessCommands(catalog *nativeCatalog, plugins []engine.HarnessPlugin) (func(), error) {
	reserved := map[string]bool{"help": true, "completion": true, "__complete": true, "__completeNoDesc": true}
	for _, cmd := range harnessRoot.Commands() {
		reserved[cmd.Name()] = true
		for _, alias := range cmd.Aliases {
			reserved[alias] = true
		}
	}
	catalog.commandDefaults = make(map[string]profile.Provider)
	var commands []*cobra.Command
	seen := make(map[string]bool)
	for _, p := range plugins {
		command := p.Command
		if command == nil {
			continue
		}
		if reserved[command.Name] {
			return nil, fmt.Errorf("native command name %q is reserved", command.Name)
		}
		if seen[command.Name] {
			continue
		}
		seen[command.Name] = true
		impl, err := p.Provider()
		if err != nil {
			return nil, err
		}
		catalog.commandDefaults["command."+command.Name] = impl
		commands = append(commands, &cobra.Command{Use: command.Name + " [args...]", Short: command.Description, RunE: runHarnessCommand})
	}
	for _, cmd := range commands {
		harnessRoot.AddCommand(cmd)
	}
	return func() { harnessRoot.RemoveCommand(commands...) }, nil
}

func runHarnessCommand(cmd *cobra.Command, args []string) error {
	plan, err := activeHarnessPlan()
	if err != nil {
		return err
	}
	id := "command." + cmd.Name()
	provider := plan.Choice(id)
	catalog := nativeRegistry.Load()
	if catalog == nil || catalog.definitions[provider].Command == nil {
		return fmt.Errorf("command %s has no mounted provider", cmd.Name())
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	return catalog.definitions[provider].Command.Run(cmd.Context(), engine.ApplicationContext{
		Args: slices.Clone(args), Workspace: cwd, Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(), Config: plan.Config(id),
	})
}
