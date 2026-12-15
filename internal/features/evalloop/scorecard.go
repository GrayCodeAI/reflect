package evalloop

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// SuiteBreakdown summarizes benchmark metrics for a single eval suite.
type SuiteBreakdown struct {
	Suite            string  `json:"suite"`
	Trials           int     `json:"trials"`
	Passed           int     `json:"passed"`
	Failed           int     `json:"failed"`
	Errors           int     `json:"errors"`
	PassRate         float64 `json:"pass_rate"`
	AvgScore         float64 `json:"avg_score"`
	ClarifiedCount   int     `json:"clarified_count,omitempty"`
	AvgEarlyQuestion float64 `json:"avg_early_question_score,omitempty"`
	TotalTokens      int     `json:"total_tokens"`
	TotalCostUSD     float64 `json:"total_cost_usd"`
}

// Scorecard aggregates pass@1, ClarifyCodeBench early-question timing, tokens,
// cost, and latency across one evaluation run.
type Scorecard struct {
	Commit          string           `json:"commit"`
	Model           string           `json:"model,omitempty"`
	Provider        string           `json:"provider,omitempty"`
	TotalTrials     int              `json:"total_trials"`
	PassedTrials    int              `json:"passed_trials"`
	PassAt1         float64          `json:"pass_at_1"`
	AvgEarlyClarify float64          `json:"avg_early_question_score,omitempty"`
	TotalTokens     int              `json:"total_tokens"`
	TotalCostUSD    float64          `json:"total_cost_usd"`
	TotalDurationMs int64            `json:"total_duration_ms"`
	Suites          []SuiteBreakdown `json:"suites,omitempty"`
}

// BuildScorecard aggregates per-suite and overall benchmark metrics from trials.
func BuildScorecard(trials []Trial, commit string) Scorecard {
	if commit == "" {
		commit = "unknown"
	}
	sc := Scorecard{
		Commit:      commit,
		TotalTrials: len(trials),
	}

	type acc struct {
		trials         int
		passed         int
		failed         int
		errors         int
		scoreSum       float64
		clarifyTracked int
		clarifiedCount int
		earlySum       float64
		tokens         int
		cost           float64
	}
	bySuite := make(map[string]*acc)
	var earlyTracked int
	var earlyTotal float64

	for _, t := range trials {
		if sc.Model == "" && t.Model != "" {
			sc.Model = t.Model
			sc.Provider = t.Provider
		}
		suiteName := t.Suite
		if suiteName == "" {
			suiteName = "single"
		}
		a := bySuite[suiteName]
		if a == nil {
			a = &acc{}
			bySuite[suiteName] = a
		}
		a.trials++
		a.scoreSum += t.Score
		a.tokens += t.TokensUsed
		a.cost += t.CostUSD
		sc.TotalTokens += t.TokensUsed
		sc.TotalCostUSD += t.CostUSD
		if d, err := time.ParseDuration(t.Duration); err == nil {
			sc.TotalDurationMs += d.Milliseconds()
		}

		switch t.Status {
		case "passed":
			a.passed++
			sc.PassedTrials++
		case "failed":
			a.failed++
		case "error":
			a.errors++
		}

		if t.Clarified != nil {
			a.clarifyTracked++
			earlyTracked++
			if *t.Clarified {
				a.clarifiedCount++
			}
			a.earlySum += t.EarlyQuestionScore
			earlyTotal += t.EarlyQuestionScore
		}
	}

	if sc.TotalTrials > 0 {
		sc.PassAt1 = float64(sc.PassedTrials) / float64(sc.TotalTrials)
	}
	if earlyTracked > 0 {
		sc.AvgEarlyClarify = earlyTotal / float64(earlyTracked)
	}

	preferredOrder := map[string]int{"single": 0, "spec": 1, "clarify": 2}
	suiteNames := make([]string, 0, len(bySuite))
	for name := range bySuite {
		suiteNames = append(suiteNames, name)
	}
	sort.Slice(suiteNames, func(i, j int) bool {
		pi, okI := preferredOrder[suiteNames[i]]
		pj, okJ := preferredOrder[suiteNames[j]]
		if okI && okJ {
			return pi < pj
		}
		if okI != okJ {
			return okI
		}
		return suiteNames[i] < suiteNames[j]
	})

	for _, name := range suiteNames {
		a := bySuite[name]
		b := SuiteBreakdown{
			Suite:          name,
			Trials:         a.trials,
			Passed:         a.passed,
			Failed:         a.failed,
			Errors:         a.errors,
			PassRate:       float64(a.passed) / float64(a.trials),
			AvgScore:       a.scoreSum / float64(a.trials),
			ClarifiedCount: a.clarifiedCount,
			TotalTokens:    a.tokens,
			TotalCostUSD:   a.cost,
		}
		if a.clarifyTracked > 0 {
			b.AvgEarlyQuestion = a.earlySum / float64(a.clarifyTracked)
		}
		sc.Suites = append(sc.Suites, b)
	}
	return sc
}

// FormatScorecardMarkdown formats a Scorecard into a concise Markdown report table.
func FormatScorecardMarkdown(sc Scorecard) string {
	var b strings.Builder
	b.WriteString("## Scorecard Summary\n\n")
	fmt.Fprintf(&b, "- Commit: `%s` | Pass@1: **%.1f%%** (%d/%d) | Tokens: %d | Cost: $%.6f | Elapsed: %dms\n",
		sc.Commit, sc.PassAt1*100, sc.PassedTrials, sc.TotalTrials, sc.TotalTokens, sc.TotalCostUSD, sc.TotalDurationMs)
	if sc.AvgEarlyClarify > 0 {
		fmt.Fprintf(&b, "- ClarifyCodeBench Avg Early-Question Score: **%.2f**\n", sc.AvgEarlyClarify)
	}
	if len(sc.Suites) == 0 {
		return strings.TrimSpace(b.String())
	}
	b.WriteString("\n| Suite | Trials | Passed | Pass@1 | Avg Score | Early Clarify | Tokens | Cost USD |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, s := range sc.Suites {
		early := "-"
		if s.ClarifiedCount > 0 || s.Suite == "clarify" {
			early = fmt.Sprintf("%.2f", s.AvgEarlyQuestion)
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %.1f%% | %.2f | %s | %d | %.6f |\n",
			mdCell(s.Suite), s.Trials, s.Passed, s.PassRate*100, s.AvgScore, early, s.TotalTokens, s.TotalCostUSD)
	}
	return strings.TrimSpace(b.String())
}
