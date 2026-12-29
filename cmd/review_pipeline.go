package cmd

import (
	"context"
	"fmt"
	"strings"

	reviewcontracts "github.com/GrayCodeAI/reflect/internal/contracts/review"
	contracts "github.com/GrayCodeAI/reflect/internal/contracts/types"
	reviewfeature "github.com/GrayCodeAI/reflect/internal/features/review"
)

// Compatibility aliases keep existing command and workflow code stable while
// the review capability is owned by its feature package.
type (
	ReviewChatFn  = reviewfeature.ChatFunc
	ReviewConcern = reviewfeature.Concern
	ReviewFinding = reviewfeature.Finding
)

func DefaultConcerns() []ReviewConcern {
	return reviewfeature.DefaultConcerns()
}

// Validate the whole selection before claiming the commit or calling a model.
func selectReviewConcerns(value string) ([]ReviewConcern, error) {
	all := DefaultConcerns()
	if strings.TrimSpace(value) == "" {
		return all, nil
	}
	known := make(map[string]bool, len(all))
	names := make([]string, 0, len(all))
	for _, c := range all {
		known[c.Name] = false
		names = append(names, c.Name)
	}
	for _, item := range strings.Split(value, ",") {
		name := strings.ToLower(strings.TrimSpace(item))
		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("unknown review concern %q (choose from %s)", item, strings.Join(names, ", "))
		}
		known[name] = true
	}
	picked := make([]ReviewConcern, 0, len(all))
	for _, c := range all {
		if known[c.Name] {
			picked = append(picked, c)
		}
	}
	return picked, nil
}

func RunReviewPipeline(ctx context.Context, files []string, concerns []ReviewConcern, chatFn ReviewChatFn) ([]ReviewFinding, string) {
	return reviewfeature.Run(ctx, files, concerns, chatFn)
}

func FormatReviewReport(findings []ReviewFinding) string {
	return reviewfeature.FormatReport(findings)
}

func buildReviewPrompt(files []string, concern ReviewConcern) string {
	return reviewfeature.BuildPrompt(files, concern)
}

func parseReviewFindings(response, concernName string) []ReviewFinding {
	return reviewfeature.ParseFindings(response, concernName)
}

func reviewForConcern(ctx context.Context, files []string, concern ReviewConcern, chatFn ReviewChatFn) []ReviewFinding {
	return reviewfeature.RunConcern(ctx, files, concern, chatFn)
}

func deduplicateFindings(findings []ReviewFinding) []ReviewFinding {
	return reviewfeature.DeduplicateFindings(findings)
}

func sortBySeverity(findings []ReviewFinding) {
	reviewfeature.SortBySeverity(findings)
}

// evaluateReview is the single decision point for persisted review outcomes.
func evaluateReview(ctx context.Context, diff string, concerns []ReviewConcern, chat ReviewChatFn) (ReviewStatus, *reviewcontracts.Result, error) {
	findings, report, err := reviewfeature.RunChecked(ctx, []string{diff}, concerns, chat)
	result := reviewResultFromFindings(findings, report)
	switch {
	case err != nil:
		return ReviewStatusFailed, result, err
	case len(findings) > 0:
		return ReviewStatusOpen, result, nil
	default:
		return ReviewStatusPassed, result, nil
	}
}

// reviewResultFromFindings converts the pipeline's findings into the neutral
// review contract, populating stats so downstream surfaces (status, show,
// graph observations) see a complete result.
func reviewResultFromFindings(findings []ReviewFinding, report string) *reviewcontracts.Result {
	bySeverity := map[contracts.Severity]int{}
	byConcern := map[string]int{}
	out := make([]reviewcontracts.Finding, 0, len(findings))
	var confidenceSum float64
	for _, f := range findings {
		sev, err := contracts.ParseSeverityStrict(f.Severity)
		if err != nil {
			sev = contracts.SeverityInfo
		}
		bySeverity[sev]++
		byConcern[f.Concern]++
		confidenceSum += 0.8
		out = append(out, reviewcontracts.Finding{
			Concern:    f.Concern,
			Severity:   sev,
			File:       f.File,
			Line:       f.Line,
			Message:    f.Message,
			Fix:        f.Fix,
			Confidence: 0.8,
		})
	}
	avg := 0.0
	if len(out) > 0 {
		avg = confidenceSum / float64(len(out))
	}
	return &reviewcontracts.Result{
		Findings: out,
		Report:   report,
		Stats: reviewcontracts.Stats{
			FindingsTotal:     len(out),
			BySeverity:        bySeverity,
			ByConcern:         byConcern,
			AverageConfidence: avg,
		},
	}
}
