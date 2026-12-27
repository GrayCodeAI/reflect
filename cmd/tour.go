package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/gitcmd"
	"github.com/GrayCodeAI/reflect/internal/hunkreview"
	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use:   "tour",
		Short: "Try reviewing and undoing a change offline",
		Long:  "Watch Reflect edit a temporary file, review the diff and undo the edit. Requires Git. No account, model or project needed.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := interruptible(cmd.Context())
			defer stop()
			patch, err := runTour(ctx)
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), tourGuide, patch)
			return err
		},
	})
}

const tourGuide = `Reflect tour  •  Offline, in a temporary project

1. Make a change
   We saved a copy of welcome.txt, then changed its greeting.

2. Review the diff
   The minus line shows what was there. The plus line shows the edit.

%s

3. Undo and verify
   We rejected the change and read welcome.txt again.
   Verified byte for byte against the original. The temporary project is gone.

Try this in a project you trust
   Start with reflect and use /config to choose a provider.
   Ask "Where does this project start? Explain without editing."
   Press Ctrl+C to stop a running turn. Review any edits already made.
   Open /hunks before the next turn. Press a to keep an edit or r to reject it.
   File recovery cannot undo shell side effects.
   Run reflect verify in your terminal to run discovered project checks.
`

// Return the actual reviewed patch only after cleanup. Even a closed output
// pipe cannot interrupt removal of the temporary project and shadow.
func runTour(ctx context.Context) (patch string, err error) {
	if err := context.Cause(ctx); err != nil {
		return "", err
	}
	if _, err := exec.LookPath("git"); err != nil {
		return "", fmt.Errorf("install Git to run the offline tour: %w", err)
	}
	// The tracker invokes Git with the caller's environment. Don't allow a
	// Git hook or shell to redirect its operations into another repository.
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY"} {
		if os.Getenv(key) != "" {
			return "", fmt.Errorf("run the tour in a shell with %s unset to keep the sample isolated", key)
		}
	}
	base, err := tourDir(os.TempDir())
	if err != nil {
		return "", err
	}
	cwd, err := tourDir(".")
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(cwd, base); err == nil && filepath.IsLocal(rel) {
		return "", errors.New("choose a temporary directory outside the current directory to keep the tour isolated")
	}
	dir, err := os.MkdirTemp(base, "reflect-tour-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	return tourDemo(ctx, dir)
}

func tourDir(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func tourDemo(ctx context.Context, dir string) (string, error) {
	// A temporary directory may itself be inside a checkout. Give the
	// tracker a private Git root so BeginTurn never snapshots its parent.
	initRepo := gitcmd.Command(ctx, "init", "--quiet", "--template=", "project")
	initRepo.Dir = dir
	if err := initRepo.Run(); err != nil {
		return "", fmt.Errorf("initialize the temporary Git project: %w", err)
	}
	root := filepath.Join(dir, "project")
	// Preserve the exact sample bytes even with core.autocrlf enabled.
	if err := os.WriteFile(filepath.Join(root, ".gitattributes"), []byte("welcome.txt -text -filter -working-tree-encoding\n"), 0o600); err != nil {
		return "", err
	}
	const original = "Welcome, team!\n"
	path := filepath.Join(root, "welcome.txt")
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		return "", err
	}
	tracker := hunkreview.NewTrackerWithShadow(root, "tour", filepath.Join(dir, "tour"))
	if err := tracker.BeginTurn(ctx); err != nil {
		return "", err
	}
	if err := context.Cause(ctx); err != nil {
		return "", err
	}
	tracker.BeforeMutate(path)
	if err := os.WriteFile(path, []byte("Welcome, explorers!\n"), 0o600); err != nil {
		return "", err
	}
	tracker.AfterMutate(path)
	hunks, err := tracker.Hunks(ctx)
	if err != nil {
		return "", err
	}
	if len(hunks) != 1 || hunks[0].File != "welcome.txt" {
		return "", errors.New("could not isolate the sample edit for review")
	}
	if err := tracker.RejectHunk(ctx, hunks[0].ID); err != nil {
		return "", fmt.Errorf("undo the sample edit: %w", err)
	}
	restored, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if string(restored) != original {
		return "", errors.New("restored file differs from the original")
	}
	return strings.TrimSpace(hunks[0].Patch), nil
}
