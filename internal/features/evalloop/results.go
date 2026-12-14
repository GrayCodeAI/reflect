package evalloop

import (
	"fmt"
	"os"
	"strings"
)

// FormatResultsTable renders a publishable per-run results table. Model and
// provider are pinned per trial row (recorded in result.json/config.json),
// and the commit is stated in the header so numbers are attributable to one
// version. This table reports Reflect's own scripted/case trials only —
// it makes no SWE-bench or external-benchmark claim.
func FormatResultsTable(trials []Trial, commit string) string {
	if commit == "" {
		commit = "unknown"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Eval results\n\n")
	fmt.Fprintf(&b, "Commit: `%s` · Trials: %d (passed %d, failed %d, errors %d)\n\n",
		commit, len(trials), countStatus(trials, "passed"), countStatus(trials, "failed"), countStatus(trials, "error"))
	b.WriteString("| Task | Model | Provider | Status | Score | Tokens | Cost USD | Duration | Repro hash |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, t := range trials {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %.2f | %d | %.6f | %s | %s |\n",
			mdCell(t.Task), mdCell(t.Model), mdCell(t.Provider), t.Status,
			t.Score, t.TokensUsed, t.CostUSD, mdCell(t.Duration), shortHash(t.ReproHash))
	}
	b.WriteString("\nModel/config are pinned per trial in each trial's config.json; ")
	b.WriteString("trajectory.json is ATIF-v1.8. Scripted smoke trials are not model scores.\n")
	if len(trials) > 0 {
		b.WriteByte('\n')
		b.WriteString(FormatScorecardMarkdown(BuildScorecard(trials, commit)))
		b.WriteByte('\n')
	}
	return b.String()
}

func countStatus(trials []Trial, status string) int {
	n := 0
	for _, t := range trials {
		if t.Status == status {
			n++
		}
	}
	return n
}

func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	if s == "" {
		return "-"
	}
	return s
}

// WriteResultsTable writes the results table file (0644: it is meant to be
// publishable, unlike the private 0600 trial artifacts).
func WriteResultsTable(path string, trials []Trial, commit string) error {
	if err := os.WriteFile(path, []byte(FormatResultsTable(trials, commit)), 0o644); err != nil { // #nosec G306 -- publishable results table
		return fmt.Errorf("write results table: %w", err)
	}
	return nil
}
