package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/gofrs/flock"
	"github.com/spf13/cobra"
)

// gc runs storage garbage collection over reflect's local state:
// compressing old sessions, removing stale lock/temp artifacts, and
// (with --prune) deleting sessions older than a threshold. It mirrors
// Storage garbage collection over reflect's own
// on-disk layout, never on live sessions.

var (
	gcOlderThan  string
	gcPrune      bool
	gcDryRun     bool
	gcJSON       bool
	gcNoCompress bool
)

var gcCmd = &cobra.Command{
	Use:   "gc",
	Short: "Run storage garbage collection (compress old sessions, remove stale artifacts)",
	Long: `Collect garbage in reflect's local state directory:

  * compress session files older than --older-than (default 30d); they stay
    listed and can be resumed
  * remove unused *.lock and *.tmp artifacts older than --older-than
  * with --prune, delete sessions older than --older-than

Live (recently updated) sessions are never touched. Use --dry-run to
preview, --json for machine-readable output.`,
	Args: cobra.NoArgs,
	RunE: runGC,
}

func init() {
	gcCmd.Flags().StringVar(&gcOlderThan, "older-than", "30d", "age threshold for compression/pruning (e.g. 24h, 7d, 30d)")
	gcCmd.Flags().BoolVar(&gcPrune, "prune", false, "delete sessions older than the threshold instead of only compressing them")
	gcCmd.Flags().BoolVar(&gcDryRun, "dry-run", false, "print what would be done without changing anything")
	gcCmd.Flags().BoolVar(&gcJSON, "json", false, "output JSON")
	gcCmd.Flags().BoolVar(&gcNoCompress, "no-compress", false, "skip session compression (only stale artifacts / pruning)")
	rootCmd.AddCommand(gcCmd)
}

type gcResult struct {
	SessionsDir string `json:"sessions_dir"`
	Compressed  int    `json:"compressed"`
	Pruned      int    `json:"pruned"`
	Artifacts   int    `json:"artifacts_removed"`
	DryRun      bool   `json:"dry_run"`
	OlderThan   string `json:"older_than"`
}

func runGC(cmd *cobra.Command, _ []string) error {
	duration, err := parseGCAge(gcOlderThan)
	if err != nil {
		return err
	}
	dir := storage.SessionsDir()
	result := gcResult{SessionsDir: dir, DryRun: gcDryRun, OlderThan: gcOlderThan}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		if gcJSON {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), mustJSON(result))
		} else {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No sessions directory; nothing to collect.")
		}
		return nil
	}
	cutoff := time.Now().Add(-duration)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		info, err := e.Info()
		if err != nil {
			continue
		}
		if !info.ModTime().Before(cutoff) {
			continue
		}
		switch {
		case strings.HasSuffix(name, ".lock") || strings.HasSuffix(name, ".tmp"):
			if collect(cmd, "remove stale artifact", filepath.Join(dir, name)) {
				result.Artifacts++
			}
		case gcPrune && !info.IsDir() && sessionIDFromName(name) != "":
			if collect(cmd, "prune", filepath.Join(dir, name)) {
				result.Pruned++
			}
		case gcDryRun && !gcPrune && !gcNoCompress && filepath.Ext(name) == ".jsonl":
			if collect(cmd, "compress", filepath.Join(dir, name)) {
				result.Compressed++
			}
		}
	}
	// CompressOldSessions handles the whole directory in one pass.
	if !gcPrune && !gcNoCompress && !gcDryRun {
		if result.Compressed, err = session.CompressOldSessions(duration); err != nil {
			return err
		}
	}
	if gcJSON {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), mustJSON(result))
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "gc: compressed=%d pruned=%d artifacts=%d dry_run=%v\n",
		result.Compressed, result.Pruned, result.Artifacts, gcDryRun)
	return nil
}

// collect removes one file, or only names it in a dry run. It reports whether
// the file counts. A lock that a running session holds is left alone: without
// the file a second process could open the same session.
func collect(cmd *cobra.Command, action, path string) bool {
	if strings.HasSuffix(path, ".lock") {
		lock := flock.New(path)
		if free, err := lock.TryLock(); err != nil || !free {
			return false
		}
		defer func() { _ = lock.Unlock() }()
	}
	if gcDryRun {
		if !gcJSON {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "would %s %s\n", action, filepath.Base(path))
		}
		return true
	}
	return os.Remove(path) == nil
}

func sessionIDFromName(name string) string {
	for _, suffix := range []string{".jsonl.zstd", ".jsonl.gz", ".jsonl", ".json", ".gz"} {
		if strings.HasSuffix(name, suffix) {
			return strings.TrimSuffix(name, suffix)
		}
	}
	return ""
}

func parseGCAge(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("invalid age %q", s)
	}
	// Accept Go durations plus day suffix.
	if strings.HasSuffix(s, "d") {
		n, err := parseGCNumber(s[:len(s)-1])
		if err != nil {
			return 0, err
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

func parseGCNumber(s string) (int, error) {
	var n int
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &n)
	return n, err
}

func mustJSON(v any) string {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(out)
}
