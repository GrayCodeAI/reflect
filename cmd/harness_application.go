package cmd

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/spf13/cobra"
)

func runProfileApplication(cmd *cobra.Command, args []string) (bool, error) {
	plan := mountedHarness.Load()
	if plan == nil {
		return false, nil
	}
	name := plan.Choice("application")
	if name == "" || name == "app.cli" {
		return false, nil
	}

	var target *cobra.Command
	switch name {
	case "app.acp":
		target = acpCmd
	case "app.web":
		target = webCmd
	case "app.headless":
		target = execCmd
		format, previousModel, turns, ephemeral, resume := execOutputFormat, execModel, execMaxTurns, execEphemeral, execSessionID
		defer func() {
			execOutputFormat, execModel, execMaxTurns, execEphemeral, execSessionID = format, previousModel, turns, ephemeral, resume
		}()
		execOutputFormat, execModel, execMaxTurns, execEphemeral, execSessionID = outputFormat, model, maxTurns, noSessionPersistence, resumeID
		if promptFlag != "" {
			args = []string{promptFlag}
		}
		if len(args) == 0 {
			args = []string{"-"}
		} else {
			args = []string{strings.Join(args, " ")}
		}
	default:
		cwd, err := os.Getwd()
		if err != nil {
			return true, err
		}
		catalog := nativeRegistry.Load()
		if catalog == nil || catalog.definitions[name].Application == nil {
			return true, fmt.Errorf("missing application provider %q", name)
		}
		return true, catalog.definitions[name].Application(cmd.Context(), engine.ApplicationContext{
			Args: slices.Clone(args), Workspace: cwd, Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(), Config: plan.Config("application"),
		})
	}
	if !harnessCommandEnabled(target, plan) {
		return true, fmt.Errorf("application %s requires enabled command %q", name, target.Name())
	}
	if err := target.ValidateArgs(args); err != nil {
		return true, err
	}
	prev := target.Context()
	target.SetContext(cmd.Context())
	defer target.SetContext(prev)
	return true, target.RunE(target, args)
}
