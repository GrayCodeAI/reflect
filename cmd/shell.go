package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/spf13/cobra"
)

// bash, sh, and zsh run the real shell with inherited stdio,
// Arguments are passed
// through untouched; the process exits with the shell's code.

func makeShellCmd(name string) *cobra.Command {
	return &cobra.Command{
		Use:                name + " [args...]",
		Short:              fmt.Sprintf("Run %s (all arguments go to %s)", name, name),
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			shell, err := exec.LookPath(name)
			if err != nil {
				return fmt.Errorf("%s: not found in PATH", name)
			}
			c := exec.CommandContext(cmd.Context(), shell, args...) // #nosec G204 -- user-supplied shell + args
			c.Stdin = os.Stdin
			c.Stdout = os.Stdout
			c.Stderr = os.Stderr
			if err := c.Run(); err != nil {
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) {
					if code := exitErr.ExitCode(); code != 0 {
						// Exit with the shell's code, not a generic 1.
						os.Exit(code)
					}
				}
				return err
			}
			return nil
		},
	}
}

func init() {
	rootCmd.AddCommand(makeShellCmd("bash"))
	rootCmd.AddCommand(makeShellCmd("sh"))
	rootCmd.AddCommand(makeShellCmd("zsh"))
}
