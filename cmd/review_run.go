package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	reviewcontracts "github.com/GrayCodeAI/reflect/internal/contracts/review"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
	"github.com/spf13/cobra"
)

var (
	reviewRunBackground bool
	reviewRunModel      string
	reviewRunConcerns   string
	reviewRunTimeout    time.Duration
)

var reviewRunCmd = &cobra.Command{
	Use:   "run <sha>",
	Short: "Review a specific commit",
	Args:  cobra.ExactArgs(1),
	RunE:  runReviewRun,
}

func init() {
	reviewRunCmd.Flags().BoolVar(&reviewRunBackground, "background", false, "Run silently (for hook use)")
	reviewRunCmd.Flags().StringVar(&reviewRunModel, "model", "", "LLM model for review")
	reviewRunCmd.Flags().StringVar(&reviewRunConcerns, "concerns", "", "Comma-separated concerns")
	reviewRunCmd.Flags().DurationVar(&reviewRunTimeout, "timeout", 3*time.Minute, "Review timeout")
	reviewCmd.AddCommand(reviewRunCmd)
}

func runReviewRun(cmd *cobra.Command, args []string) error {
	ctx, stop := interruptible(cmd.Context())
	defer stop()
	concerns, err := selectReviewConcerns(reviewRunConcerns)
	if err != nil {
		return silentErr(err, "select review checks")
	}
	sha, err := resolveReviewCommit(ctx, args[0])
	if err != nil {
		return silentErr(err, "resolve commit")
	}

	store, err := openCurrentReviewStore()
	if err != nil {
		return silentErr(err, "open review store")
	}
	defer func() { _ = store.Close() }()

	id, err := store.Start(sha)
	if err != nil {
		return silentErr(err, "start review")
	}
	if id == 0 {
		if !reviewRunBackground {
			existing, err := store.GetBySHA(sha)
			if err != nil {
				return fmt.Errorf("load existing review: %w", err)
			}
			fmt.Printf("%s\n", auditTint("Commit "+sha[:8]+" already has a review (status: ", textMuted)+auditTint(string(existing.Status), reviewStatusColor(existing.Status))+auditTint(")", textMuted))
		}
		return nil
	}

	// Get commit diff.
	diff, err := getCommitDiff(ctx, sha)
	if err != nil {
		if statusErr := store.SetStatus(id, ReviewStatusFailed); statusErr != nil {
			return silentErr(statusErr, "mark review failed")
		}
		return silentErr(err, "get commit diff")
	}
	if strings.TrimSpace(diff) == "" {
		if statusErr := store.SetStatus(id, ReviewStatusPassed); statusErr != nil {
			return silentErr(statusErr, "mark review passed")
		}
		if !reviewRunBackground {
			fmt.Println(auditTint("Empty diff — nothing to review.", textMuted))
		}
		return nil
	}

	// Live progress for the slow review stages. TTY-aware: animates the active
	// step on a terminal, prints clean static lines when piped, and stays
	// silent in background/hook mode. The deferred Abort guarantees the
	// spinner goroutine never leaks past an error return.
	var prog *CLIProgress
	if !reviewRunBackground {
		prog = NewCLIProgress("Review", []string{"Building model", "Reviewing code", "Saving results"})
		defer prog.Abort()
	}
	step := func(i int) {
		if prog != nil {
			prog.StartStep(i)
		}
	}
	done := func(i int) {
		if prog != nil {
			prog.CompleteStep(i)
		}
	}
	finish := func() {
		if prog != nil {
			prog.Done()
		}
	}

	// Resolve the provider through Reflect's Relay engine boundary.
	selection := reflectconfig.EffectiveSelection(ctx, reflectconfig.SelectionOptions{
		ProviderOverride: strings.TrimSpace(provider),
		ModelOverride:    strings.TrimSpace(reviewRunModel),
	})
	step(0)
	chatProvider, providerID, err := engine.BuildChatProvider(ctx, selection, strings.TrimSpace(provider))
	if err != nil {
		if prog != nil {
			prog.FailStep(0, "Provider unavailable")
		}
		if statusErr := store.SetStatus(id, ReviewStatusFailed); statusErr != nil {
			return silentErr(statusErr, "mark review failed")
		}
		return silentErr(fmt.Errorf("resolve engine transport: %w", err), "init provider")
	}
	done(0)
	step(1)

	if reviewRunTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, reviewRunTimeout)
		defer cancel()
	}

	model := selection.Model
	if reviewRunModel != "" {
		model = reviewRunModel
	}
	chatFn := func(chatCtx context.Context, prompt string) (string, error) {
		resp, chatErr := chatProvider.Chat(chatCtx, []types.RelayMessage{{Role: "user", Content: prompt}}, types.ChatOptions{
			Provider: providerID,
			Model:    model,
		})
		if chatErr != nil {
			return "", chatErr
		}
		if resp == nil {
			return "", fmt.Errorf("review model returned no response")
		}
		return resp.Content, nil
	}

	status, result, reviewErr := evaluateReview(ctx, diff, concerns, chatFn)

	if reviewErr != nil && prog != nil {
		prog.FailStep(1, "Review incomplete")
	} else {
		done(1)
	}
	step(2)

	if err := store.Update(id, status, result); err != nil {
		if prog != nil {
			prog.FailStep(2, "Could not save the review")
		}
		return silentErr(err, "store result")
	}
	done(2)
	finish()

	if reviewErr != nil {
		return silentErr(reviewErr, "review")
	}
	if !reviewRunBackground {
		printReviewSummary(sha, result)
	}
	return nil
}

func printReviewSummary(sha string, result *reviewcontracts.Result) {
	if len(result.Findings) == 0 {
		fmt.Printf("%s %s — no issues found\n",
			auditTint(icons.CheckBold(), doneGreen),
			auditTint(sha[:8], textPrimary))
		return
	}
	maxSev := result.MaxSeverity()
	fmt.Printf("%s %s — %d findings (max severity: %s)\n",
		auditTint(icons.Alert(), errorCoral),
		auditTint(sha[:8], textPrimary),
		len(result.Findings),
		auditTint(maxSev.String(), reviewSeverityColor(maxSev)))
	for _, f := range result.Findings {
		fmt.Printf("  %s %s\n",
			auditTint(fmt.Sprintf("[%s]", f.Severity.String()), reviewSeverityColor(f.Severity)),
			auditTint(fmt.Sprintf("%s:%d", f.File, f.Line), textPrimary)+auditTint(" — "+f.Message, textMuted))
	}
}

// silentErr suppresses errors in background mode, prints otherwise.
func silentErr(err error, context string) error {
	if reviewRunBackground {
		return nil
	}
	return fmt.Errorf("%s: %w", context, err)
}
