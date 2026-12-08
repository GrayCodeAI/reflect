package cmd

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/installtxn"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/spf13/cobra"
)

func newPluginMarketplaceGenerateCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:     "generate <directory-or-plugin.json>...",
		Short:   "Generate a marketplace index from local Reflect packages",
		Long:    "Build a sorted JSON index from each explicitly named package. The install repository comes from plugin.json or the package root's Git origin. Generation reads local metadata without fetching repositories or executing plugins.",
		Example: "  reflect plugin marketplace generate ./go-review ./notes/plugin.json -o index.json",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if output == "" || strings.EqualFold(filepath.Base(output), "plugin.json") {
				return errors.New("choose an index output path other than plugin.json, or - for stdout")
			}
			data, err := plugin.GenerateMarketplaceIndex(cmd.Context(), args)
			if err != nil {
				return err
			}
			if output == "-" {
				_, err := cmd.OutOrStdout().Write(data)
				return err
			}
			return installtxn.WriteFileAtomically(output, data, 0o600)
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "-", "Index file to write (- for stdout)")
	return cmd
}
