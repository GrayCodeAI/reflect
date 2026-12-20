package cmd

import (
	"fmt"
	"io"
	"os"

	"github.com/GrayCodeAI/reflect/internal/token"
	"github.com/spf13/cobra"
)

// compress compresses text files with reflect's deterministic
// token-budget compressor (minus the
// model-rewrite rounds, which require a provider). Globs are expanded
// by the shell; each file is compressed locally and written to
// --out (single file) or back in place with -i.

var (
	compressOut     string
	compressInPlace bool
	compressRounds  int
	compressBudget  int
)

var compressCmd = &cobra.Command{
	Use:   "compress [flags] <file...>",
	Short: "Compress text files to a token budget (deterministic, offline)",
	Long: `Compress one or more text files with reflect's deterministic
token-budget pipeline: whitespace normalization, repeated-line and
cycle collapse, near-duplicate collapse, then budget enforcement.

  compress notes.md -o notes.compressed.md
  compress a.md b.md -i
  compress notes.md --budget 200

--rounds and --agents are accepted for compatibility with model-rewrite interfaces but are
accepted for compatibility; the local pipeline is deterministic and
does not call a model.`,
	Args: cobra.MinimumNArgs(1),
	RunE: runCompress,
}

func init() {
	compressCmd.Flags().StringVarP(&compressOut, "out", "o", "", "write the approved text here instead of stdout (single file)")
	compressCmd.Flags().BoolVarP(&compressInPlace, "in-place", "i", false, "overwrite each source file with its compressed text")
	compressCmd.Flags().IntVarP(&compressRounds, "rounds", "r", 3, "maximum drafts per file before giving up (compatibility; local pipeline is single-pass)")
	compressCmd.Flags().IntVarP(&compressBudget, "budget", "B", 0, "token budget for the compressed output (0 = no budget enforcement)")
	compressCmd.Flags().IntVarP(&compressAgents, "agents", "n", 4, "files compressed concurrently (compatibility; local pipeline is sequential)")
	rootCmd.AddCommand(compressCmd)
}

var compressAgents int

func runCompress(cmd *cobra.Command, args []string) error {
	if compressRounds <= 0 {
		return fmt.Errorf("--rounds must be a positive integer")
	}
	if compressAgents <= 0 {
		return fmt.Errorf("--agents must be a positive integer")
	}
	if compressInPlace && compressOut != "" {
		return fmt.Errorf("--in-place and --out are mutually exclusive")
	}
	if compressOut != "" && len(args) != 1 {
		return fmt.Errorf("--out requires exactly one input file")
	}
	for _, file := range args {
		data, err := os.ReadFile(file) // #nosec G304 -- user-supplied path
		if err != nil {
			return err
		}
		compressed, stats := token.Compress(string(data), compressBudget)
		switch {
		case compressInPlace:
			if err := os.WriteFile(file, []byte(compressed), 0o600); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %d -> %d tokens (saved %d, %.1f%%)\n",
				file, stats.OriginalTokens, stats.FinalTokens, stats.TokensSaved, stats.ReductionPercent)
		case compressOut != "":
			if err := os.WriteFile(compressOut, []byte(compressed), 0o600); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %d -> %d tokens (saved %d, %.1f%%)\n",
				file, stats.OriginalTokens, stats.FinalTokens, stats.TokensSaved, stats.ReductionPercent)
		default:
			_, _ = io.WriteString(cmd.OutOrStdout(), compressed)
		}
	}
	return nil
}
