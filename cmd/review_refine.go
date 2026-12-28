package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/cobra"

	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

var (
	refineMaxIter int
	refineModel   string
	refineTimeout time.Duration
)

var reviewRefineCmd = &cobra.Command{
	Use:   "refine [id...]",
	Short: "Iterative fix loop: fix, re-review, repeat until passing",
	Long: `Runs in a loop: fix findings → re-review the new commit → fix again,
until all reviews pass or --max-iterations is reached.

Uses an isolated worktree. Fix commits stay on the printed branch for inspection.`,
	RunE: runReviewRefine,
}

func init() {
	reviewRefineCmd.Flags().IntVar(&refineMaxIter, "max-iterations", 3, "Maximum fix iterations")
	reviewRefineCmd.Flags().StringVarP(&refineModel, "model", "m", "", "Model for fix agent")
	reviewRefineCmd.Flags().DurationVar(&refineTimeout, "timeout", 5*time.Minute, "Timeout per review cycle")
	reviewCmd.AddCommand(reviewRefineCmd)
}

func runReviewRefine(cmd *cobra.Command, args []string) error {
	if refineMaxIter < 1 {
		return fmt.Errorf("--max-iterations must be positive")
	}
	ctx, stop := interruptible(cmd.Context())
	defer stop()
	projectDir, err := os.Getwd()
	if err != nil {
		return err
	}
	store, err := OpenReviewStore(projectDir)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = store.Close() }()
	reviews, err := store.fixTargets(args)
	if err != nil {
		return err
	}
	if len(reviews) == 0 {
		fmt.Println(auditTint("No open reviews to refine.", textMuted))
		return nil
	}
	checkout, err := openReviewCheckout(projectDir, true)
	if err != nil {
		return err
	}
	defer checkout.close()
	fmt.Printf("Keeping review commits on %s\n", checkout.branch)

	for iter := 1; iter <= refineMaxIter; iter++ {
		fmt.Printf("%s\n", auditTint(fmt.Sprintf("── Iteration %d/%d ──", iter, refineMaxIter), reflectColor))
		var next []*ReviewRecord
		for _, r := range reviews {
			commits, err := checkout.fix(ctx, store, r.ID, refineModel)
			if err != nil {
				return fmt.Errorf("fix review #%d: %w", r.ID, err)
			}
			for _, sha := range commits {
				fmt.Println(auditTint("  Reviewing "+sha[:8]+"...", textPrimary))
				result, err := runReviewOnSHA(ctx, store, sha)
				if err != nil {
					return fmt.Errorf("review %s: %w", sha[:8], err)
				}
				if result.Status == ReviewStatusOpen {
					next = append(next, result)
				}
			}
		}
		if len(next) == 0 {
			fmt.Printf("%s All fix commits passed review on %s\n", auditTint(icons.CheckBold(), doneGreen), checkout.branch)
			return nil
		}
		reviews = next
	}
	return fmt.Errorf("%d reviews still open on %s after %d iterations", len(reviews), checkout.branch, refineMaxIter)
}

func runReviewOnSHA(ctx context.Context, store *ReviewStore, sha string) (*ReviewRecord, error) {
	reflectBin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	args := []string{"review", "run", sha}
	if refineTimeout > 0 {
		args = append(args, "--timeout", refineTimeout.String())
	}
	if refineModel != "" {
		args = append(args, "--model", refineModel)
	}
	process := exec.CommandContext(ctx, reflectBin, args...) // #nosec G204 -- the current Reflect executable
	process.Stdout, process.Stderr = os.Stdout, os.Stderr
	if err := process.Run(); err != nil {
		return nil, err
	}
	// A post-commit hook may have claimed the review first. A successful
	// child exit in that case says nothing about the review's result.
	return awaitReview(ctx, store, sha, refineTimeout)
}
