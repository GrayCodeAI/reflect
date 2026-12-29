package cmd

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"strings"

	"github.com/spf13/cobra"

	contracts "github.com/GrayCodeAI/reflect/internal/contracts/types"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

var reviewStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show review queue summary",
	RunE:  runReviewStatus,
}

var reviewShowCmd = &cobra.Command{
	Use:   "show [sha|id]",
	Short: "Display review findings for a commit",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runReviewShow,
}

var reviewCloseCmd = &cobra.Command{
	Use:   "close <id|sha>",
	Short: "Close a review (mark as resolved)",
	Args:  cobra.ExactArgs(1),
	RunE:  runReviewClose,
}

var reviewListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all reviews",
	RunE:  runReviewList,
}

var (
	reviewShowFormat string
	reviewListLimit  int
)

func init() {
	reviewShowCmd.Flags().StringVar(&reviewShowFormat, "format", "terminal", "Output format: terminal, json")
	reviewListCmd.Flags().IntVarP(&reviewListLimit, "limit", "n", 20, "Max reviews to show")
	reviewCmd.AddCommand(reviewStatusCmd)
	reviewCmd.AddCommand(reviewShowCmd)
	reviewCmd.AddCommand(reviewCloseCmd)
	reviewCmd.AddCommand(reviewListCmd)
}

func runReviewStatus(_ *cobra.Command, _ []string) error {
	store, err := openCurrentReviewStore()
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = store.Close() }()

	summary, err := store.Summary()
	if err != nil {
		return err
	}

	total := 0
	for _, v := range summary {
		total += v
	}
	if total == 0 {
		fmt.Println(auditTint("No reviews yet. Run 'reflect review init' to start.", textMuted))
		return nil
	}

	open := summary[ReviewStatusOpen]
	passed := summary[ReviewStatusPassed]
	fixed := summary[ReviewStatusFixed]
	failed := summary[ReviewStatusFailed]

	fmt.Printf("%s %s", auditTint("Reviews:", textMuted), auditTint(fmt.Sprintf("%d total", total), textPrimary))
	if active := summary[ReviewStatusPending] + summary[ReviewStatusRunning]; active > 0 {
		fmt.Printf(" · %s", auditTint(fmt.Sprintf("%d in progress", active), infoSky))
	}
	if open > 0 {
		fmt.Printf(" · %s", auditTint(fmt.Sprintf("%d open", open), infoSky))
	}
	if passed > 0 {
		fmt.Printf(" · %s", auditTint(fmt.Sprintf("%d passed", passed), doneGreen))
	}
	if fixed > 0 {
		fmt.Printf(" · %s", auditTint(fmt.Sprintf("%d fixed", fixed), successTeal))
	}
	if failed > 0 {
		fmt.Printf(" · %s", auditTint(fmt.Sprintf("%d failed", failed), errorCoral))
	}
	fmt.Println()

	// Show open reviews briefly.
	if open > 0 {
		reviews, err := store.ListOpen()
		if err != nil {
			return fmt.Errorf("list open reviews: %w", err)
		}
		fmt.Println()
		for _, r := range reviews {
			if r.Status != ReviewStatusOpen {
				continue
			}
			var sev color.Color = textPrimary
			if parsed, err := contracts.ParseSeverityStrict(r.MaxSeverity); err == nil {
				sev = reviewSeverityColor(parsed)
			}
			fmt.Printf("  %s %s %s %s\n",
				auditTint(fmt.Sprintf("#%d", r.ID), textPrimary),
				auditTint(r.shortSHA(), textMuted),
				auditTint(fmt.Sprintf("[%s]", r.MaxSeverity), sev),
				auditTint(fmt.Sprintf("%d findings", len(r.Findings)), textMuted))
		}
	}
	return nil
}

func runReviewShow(_ *cobra.Command, args []string) error {
	store, err := openCurrentReviewStore()
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = store.Close() }()

	var review *ReviewRecord
	if len(args) == 0 {
		// Show latest open review.
		reviews, err := store.ListOpen()
		if err != nil {
			return fmt.Errorf("list open reviews: %w", err)
		}
		if len(reviews) == 0 {
			fmt.Println(auditTint("No open reviews.", textMuted))
			return nil
		}
		review = reviews[0]
	} else {
		review, err = resolveReview(store, args[0])
		if err != nil {
			return err
		}
	}

	if reviewShowFormat == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(review)
	}

	printReviewDetail(review)
	return nil
}

func runReviewClose(_ *cobra.Command, args []string) error {
	store, err := openCurrentReviewStore()
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = store.Close() }()

	review, err := resolveReview(store, args[0])
	if err != nil {
		return err
	}

	if err := store.SetStatus(review.ID, ReviewStatusClosed); err != nil {
		return err
	}
	fmt.Printf("%s %s\n", auditTint(icons.CheckBold(), doneGreen), auditTint(fmt.Sprintf("Closed review #%d (%s)", review.ID, review.shortSHA()), textPrimary))
	return nil
}

func runReviewList(_ *cobra.Command, _ []string) error {
	store, err := openCurrentReviewStore()
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = store.Close() }()

	reviews, err := store.ListAll(reviewListLimit)
	if err != nil {
		return err
	}
	if len(reviews) == 0 {
		fmt.Println(auditTint("No reviews yet.", textMuted))
		return nil
	}

	for _, r := range reviews {
		icon := statusIcon(r.Status)
		findings := ""
		if len(r.Findings) > 0 {
			findings = auditTint(fmt.Sprintf(" %d findings", len(r.Findings)), textMuted) + " " + severityStyle(r.MaxSeverity)
		}
		fmt.Printf("%s #%-3d %s %s%s  %s\n",
			icon, r.ID, r.shortSHA(),
			auditTint(string(r.Status), reviewStatusColor(r.Status)),
			findings,
			r.CreatedAt.Format("Jan 02 15:04"))
	}
	return nil
}

func printReviewDetail(r *ReviewRecord) {
	fmt.Printf("%s %s\n", auditTint(statusIcon(r.Status), reviewStatusColor(r.Status)), auditTint(fmt.Sprintf("Review #%d — %s", r.ID, r.shortSHA()), textPrimary))
	fmt.Printf("%s\n", auditTint(fmt.Sprintf("Status: %s · Created: %s · Tokens: %d", r.Status, r.CreatedAt.Format("2006-01-02 15:04"), r.TokensUsed), textMuted))
	fmt.Println()

	if note := r.outcomeNote(); note != "" {
		fmt.Println(auditTint(note, reviewStatusColor(r.Status)))
	}
	if len(r.Findings) == 0 {
		return
	}

	fmt.Println(auditTint(fmt.Sprintf("%d Findings:", len(r.Findings)), textPrimary))
	fmt.Println()

	for i, f := range r.Findings {
		sev := severityStyle(f.Severity.String())
		fmt.Printf("  %s %s %s:%d\n",
			auditTint(fmt.Sprintf("%d.", i+1), textMuted),
			sev,
			auditTint(f.File, textPrimary), f.Line)
		fmt.Printf("     %s\n", auditTint(f.Message, textMuted))
		if f.Fix != "" {
			fmt.Printf("     %s %s\n", auditTint("Fix:", textMuted), f.Fix)
		}
		fmt.Println()
	}
}

func statusIcon(s ReviewStatus) string {
	switch s {
	case ReviewStatusPassed:
		return icons.CheckBold() + " "
	case ReviewStatusOpen:
		return icons.Alert() + " "
	case ReviewStatusFixed:
		return icons.CheckBold() + " "
	case ReviewStatusClosed:
		return icons.CloseThick() + " "
	case ReviewStatusFailed:
		return icons.CloseThick() + " "
	case ReviewStatusRunning:
		return icons.RotateVariant() + " "
	default:
		return "."
	}
}

func reviewStatusColor(s ReviewStatus) color.Color {
	switch s {
	case ReviewStatusPassed, ReviewStatusFixed:
		return doneGreen
	case ReviewStatusOpen, ReviewStatusRunning:
		return infoSky
	case ReviewStatusFailed:
		return errorCoral
	case ReviewStatusClosed:
		return textMuted
	default:
		return textPrimary
	}
}

func severityStyle(sev string) string {
	s, _ := contracts.ParseSeverityStrict(sev)
	return auditTint("["+strings.ToUpper(sev)+"]", reviewSeverityColor(s))
}

// reviewSeverityColor maps a review finding's severity to its semantic theme
// color, mirroring the audit report's severity palette.
func reviewSeverityColor(sev contracts.Severity) color.Color {
	switch sev {
	case contracts.SeverityCritical, contracts.SeverityHigh:
		return errorCoral
	case contracts.SeverityMedium:
		return warnAmber
	default:
		return infoSky
	}
}
