package cmd

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

var (
	reviewFixAll      bool
	reviewFixWorktree bool
	reviewFixModel    string
)

var reviewFixCmd = &cobra.Command{
	Use:   "fix [id...]",
	Short: "Auto-fix review findings using reflect exec",
	Long: `Feeds review findings to reflect's engine which applies fixes and commits.
Without arguments, fixes all open reviews. Specify IDs to fix specific ones.`,
	RunE: runReviewFix,
}

func init() {
	reviewFixCmd.Flags().BoolVarP(&reviewFixAll, "all", "a", false, "Fix all open reviews")
	reviewFixCmd.Flags().BoolVarP(&reviewFixWorktree, "worktree", "w", false, "Run fixes in isolated worktree")
	reviewFixCmd.Flags().StringVarP(&reviewFixModel, "model", "m", "", "Model for fix agent")
	reviewCmd.AddCommand(reviewFixCmd)
}

func runReviewFix(cmd *cobra.Command, args []string) error {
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
		fmt.Println(auditTint("No open reviews to fix.", textMuted))
		return nil
	}

	checkout, err := openReviewCheckout(projectDir, reviewFixWorktree)
	if err != nil {
		return err
	}
	defer checkout.close()
	if checkout.branch != "" {
		fmt.Printf("Keeping review commits on %s\n", checkout.branch)
	}
	for _, r := range reviews {
		fmt.Printf("%s %s\n", auditTint(icons.Bolt(), toolGold), auditTint(fmt.Sprintf("Fixing review #%d (%s)...", r.ID, r.shortSHA()), textPrimary))
		commits, err := checkout.fix(ctx, store, r.ID, reviewFixModel)
		if err != nil {
			return fmt.Errorf("fix review #%d: %w", r.ID, err)
		}
		fmt.Printf("%s %s\n", auditTint(icons.CheckBold(), doneGreen), auditTint(fmt.Sprintf("Review #%d committed at %s", r.ID, commits[len(commits)-1][:8]), doneGreen))
	}
	return nil
}

func buildFixPrompt(r *ReviewRecord) string {
	var b strings.Builder
	b.WriteString("Fix the following code review findings from commit " + r.shortSHA() + ":\n\n")

	for i, f := range r.Findings {
		b.WriteString(strconv.Itoa(i+1) + ". [" + f.Severity.String() + "] " + f.File + ":" + strconv.Itoa(f.Line) + "\n")
		b.WriteString("   " + f.Message + "\n")
		if f.Fix != "" {
			b.WriteString("   Suggested fix: " + f.Fix + "\n")
		}
		b.WriteString("\n")
	}

	b.WriteString("Apply all fixes, then commit with message 'fix: address review findings for " + r.shortSHA() + "'.\n")
	b.WriteString("Do not introduce new issues. Keep changes minimal and focused.")
	return b.String()
}
