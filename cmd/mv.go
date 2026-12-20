package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// mv moves a directory and relocates reflect session history that
// was recorded against the old path. With
// --virtual the directory itself is assumed already moved and only
// the session history is relocated.

var mvVirtual bool

var mvCmd = &cobra.Command{
	Use:   "mv <source> <destination>",
	Short: "Move a directory and relocate its saved session history",
	Long: `Move a directory and relocate reflect session history recorded
under the old path.

The destination must not exist. On a different filesystem the folder
is copied and then the original deleted. With --virtual the move is
assumed already done and only session history is relocated.`,
	Args: cobra.ExactArgs(2),
	RunE: runMv,
}

func init() {
	mvCmd.Flags().BoolVar(&mvVirtual, "virtual", false, "directory already moved: relocate session history only")
	rootCmd.AddCommand(mvCmd)
}

func runMv(cmd *cobra.Command, args []string) error {
	source, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	destination, err := filepath.Abs(args[1])
	if err != nil {
		return err
	}
	if source == destination {
		return fmt.Errorf("source and destination are the same path")
	}
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("destination %q already exists", destination)
	}
	if !mvVirtual {
		if _, err := os.Stat(source); err != nil {
			return fmt.Errorf("source %q: %w", source, err)
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return err
		}
		if err := mvMove(source, destination); err != nil {
			return err
		}
	}
	// Relocate session history: rewrite the recorded cwd in each
	// session file that references the old path. Sessions are
	// stored under REFLECT_STATE_DIR/sessions; rewriting cwd in
	// the JSONL meta line keeps --continue/--resume working.
	relocated, err := mvRelocateSessions(source, destination)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Moved %s -> %s (%d session file(s) relocated)\n", source, destination, relocated)
	return nil
}

func mvMove(source, destination string) error {
	if err := os.Rename(source, destination); err == nil {
		return nil
	}
	// Cross-device: copy recursively, then remove the original.
	if err := copyDir(source, destination); err != nil {
		return err
	}
	return os.RemoveAll(source)
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		data, err := os.ReadFile(path) // #nosec G304 -- walked from user-supplied source
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func mvRelocateSessions(source, destination string) (int, error) {
	dir := sessionsDirForMv()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	relocated := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".jsonl") && !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path) // #nosec G304 -- session store listing
		if err != nil {
			continue
		}
		// Only rewrite an exact cwd field, not arbitrary text.
		if !bytesContains(data, []byte(`"cwd":"`+source+`"`)) {
			continue
		}
		rewritten := bytesReplace(data, []byte(`"cwd":"`+source+`"`), []byte(`"cwd":"`+destination+`"`))
		if err := os.WriteFile(path, rewritten, 0o600); err == nil {
			relocated++
		}
	}
	return relocated, nil
}

func sessionsDirForMv() string {
	// Delegate to the session package's directory via an env probe:
	// REFLECT_STATE_DIR/sessions, else $XDG_STATE_HOME/reflect/sessions,
	// else ~/.local/state/reflect/sessions (storage.SessionsDir logic).
	if d := os.Getenv("REFLECT_STATE_DIR"); d != "" {
		return filepath.Join(d, "sessions")
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "reflect", "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "reflect", "sessions")
	}
	return filepath.Join(home, ".local", "state", "reflect", "sessions")
}

func bytesContains(b, sub []byte) bool { return strings.Contains(string(b), string(sub)) }
func bytesReplace(b, old, new []byte) []byte {
	return []byte(strings.ReplaceAll(string(b), string(old), string(new)))
}
