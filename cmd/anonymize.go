package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/spf13/cobra"
)

// anonymize writes a shareable copy of a session with secrets and
// absolute paths redacted. The original
// is untouched; the copy lands in --out (default ./<id>.anon).

var anonymizeOut string

var anonymizeCmd = &cobra.Command{
	Use:   "anonymize [session]",
	Short: "Write a shareable, anonymized copy of a session (secrets and paths redacted)",
	Long: `Write a shareable copy of a session with secrets redacted and
absolute paths replaced by stable mock tokens
"anonymize". The original session is never modified.

With no argument, the most recent session for the current directory
is used. The output directory defaults to ./<session-id>.anon.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runAnonymize,
}

func init() {
	anonymizeCmd.Flags().StringVarP(&anonymizeOut, "out", "o", "", "output directory (default: ./<session-id>.anon)")
	rootCmd.AddCommand(anonymizeCmd)
}

func runAnonymize(cmd *cobra.Command, args []string) error {
	var s *session.Session
	var err error
	switch {
	case len(args) > 0:
		s, err = session.Load(args[0])
		if err != nil {
			return fmt.Errorf("anonymize: load session %q: %w", args[0], err)
		}
	default:
		cwd, _ := os.Getwd()
		s, err = session.LoadLatestForCWD(cwd)
		if err != nil {
			return fmt.Errorf("anonymize: no session for %s: %w", cwd, err)
		}
	}
	outDir := anonymizeOut
	if outDir == "" {
		outDir = "./" + s.ID + ".anon"
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	redacted, err := session.Export(s, "json", true)
	if err != nil {
		return fmt.Errorf("anonymize: export: %w", err)
	}
	// Export already redacts secrets; also replace the session's own
	// absolute cwd with a mock token so paths do not leak.
	text := strings.ReplaceAll(string(redacted), s.CWD, "$HOME/project")
	text = session.RedactSecrets(text)
	if err := os.WriteFile(filepath.Join(outDir, s.ID+".json"), []byte(text), 0o600); err != nil {
		return err
	}
	if md, err := session.Export(s, "md", true); err == nil {
		_ = os.WriteFile(filepath.Join(outDir, s.ID+".md"), []byte(strings.ReplaceAll(string(md), s.CWD, "$HOME/project")), 0o600)
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Wrote anonymized copy of session %s to %s\n", s.ID, outDir)
	return nil
}
