package smartrouting

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Evaluation is the subset of eval loop's summary.json needed for model
// selection. Never follow paths from a report, run its commands or print
// model output. A report is evidence for a choice, not a provider config.
type Evaluation struct {
	Requested int     `json:"requested"`
	Passed    int     `json:"passed"`
	Failed    int     `json:"failed"`
	Errors    int     `json:"errors"`
	Trials    []Trial `json:"trials"`
	Scorecard struct {
		Commit string `json:"commit"`
	} `json:"scorecard"`
}

type Trial struct {
	Provider        string  `json:"provider"`
	Model           string  `json:"model"`
	Task            string  `json:"task"`
	Hash            string  `json:"task_hash"`
	Status          string  `json:"status"`
	Duration        string  `json:"duration"`
	CostUSD         float64 `json:"cost_usd"`
	TokensEstimated bool    `json:"tokens_estimated"`
	PriceKnown      bool    `json:"price_known"`
}

// ModelResult summarizes a run over the same graded tasks as its competitors.
// Cost is an estimate from Reflect's pricing table, never a provider invoice.
type ModelResult struct {
	Model    string        `json:"model"`
	Passed   int           `json:"passed"`
	Errors   int           `json:"errors"`
	Duration time.Duration `json:"agent_time_ns"`
	CostUSD  *float64      `json:"estimated_usd"`
}

type Comparison struct {
	Provider string        `json:"provider"`
	Tasks    int           `json:"tasks"`
	Ranked   []ModelResult `json:"ranked"`
	Order    string        `json:"order"`
}

func (c Comparison) Explanation() string {
	best := c.Ranked[0]
	return fmt.Sprintf("%s/%s passed %d/%d, %d errors, %s agent time, %s. Ranked by %s.", c.Provider, best.Model, best.Passed, c.Tasks, best.Errors, best.Duration, best.Cost(), c.Order)
}

func (r ModelResult) Cost() string {
	if r.CostUSD == nil {
		return "cost unavailable"
	}
	return fmt.Sprintf("estimated $%.6f", *r.CostUSD)
}

// CompareFiles reads only regular local files. Incomplete runs and ungraded
// prompts are unsuitable for deciding which model receives a real task.
func CompareFiles(paths []string, preferLatency bool) (Comparison, error) {
	if len(paths) < 2 {
		return Comparison{}, errors.New("model comparison requires at least two eval loop summary.json files")
	}
	runs := make([]Evaluation, len(paths))
	for i, path := range paths {
		if err := readEvaluation(path, &runs[i]); err != nil {
			return Comparison{}, fmt.Errorf("read %q: %w", path, err)
		}
	}
	return compare(runs, preferLatency)
}

func readEvaluation(path string, run *Evaluation) error {
	const limit = 32 << 20
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("expected a regular eval summary up to 32 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("eval summary exceeds 32 MiB")
	}
	return json.Unmarshal(data, run)
}

func validID(id string) bool {
	return id != "" && strings.IndexFunc(id, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) < 0
}

func compare(runs []Evaluation, preferLatency bool) (Comparison, error) {
	var report Comparison
	var tasks map[string]string
	seen := map[string]bool{}
	useCost := true
	for i, run := range runs {
		if len(run.Trials) == 0 || len(run.Trials) != run.Requested {
			return Comparison{}, fmt.Errorf("run %d is incomplete", i+1)
		}
		first := run.Trials[0]
		if i == 0 {
			report.Provider = first.Provider
			report.Tasks = len(run.Trials)
		}
		if !validID(first.Provider) || first.Provider != report.Provider || first.Provider == "scripted" || first.Provider == "offline" {
			return Comparison{}, errors.New("use evaluations from one live provider")
		}
		if run.Scorecard.Commit != runs[0].Scorecard.Commit {
			return Comparison{}, errors.New("evaluations used different Reflect revisions")
		}
		if !validID(first.Model) || seen[first.Model] {
			return Comparison{}, fmt.Errorf("run %d has a missing, invalid or duplicate model", i+1)
		}
		seen[first.Model] = true
		hashes := make(map[string]string, len(run.Trials))
		total := 0.0
		row := ModelResult{Model: first.Model, CostUSD: &total}
		for _, trial := range run.Trials {
			if trial.Provider != first.Provider || trial.Model != first.Model {
				return Comparison{}, fmt.Errorf("run %d mixes providers or models", i+1)
			}
			if _, err := hex.DecodeString(trial.Hash); len(trial.Hash) != 64 || err != nil || trial.Task == "" || hashes[trial.Task] != "" {
				return Comparison{}, fmt.Errorf("run %d has duplicate or missing task evidence", i+1)
			}
			hashes[trial.Task] = trial.Hash
			switch trial.Status {
			case "passed":
				row.Passed++
			case "failed":
			case "error":
				row.Errors++
			default:
				return Comparison{}, fmt.Errorf("run %d contains an ungraded task", i+1)
			}
			d, err := time.ParseDuration(trial.Duration)
			if err != nil || d <= 0 || d > time.Duration(math.MaxInt64)-row.Duration {
				return Comparison{}, fmt.Errorf("run %d has invalid agent duration", i+1)
			}
			row.Duration += d
			total += trial.CostUSD
			if trial.CostUSD < 0 || math.IsInf(total, 0) || math.IsNaN(total) {
				return Comparison{}, fmt.Errorf("run %d has invalid cost", i+1)
			}
			if !trial.PriceKnown || trial.TokensEstimated {
				row.CostUSD = nil
				useCost = false
			}
		}
		if row.Passed != run.Passed || row.Errors != run.Errors || len(run.Trials)-row.Passed-row.Errors != run.Failed {
			return Comparison{}, fmt.Errorf("run %d totals disagree with the recorded verdicts", i+1)
		}
		if i == 0 {
			tasks = hashes
		} else if !maps.Equal(tasks, hashes) {
			return Comparison{}, errors.New("compare identical task IDs and hashes across runs")
		}
		report.Ranked = append(report.Ranked, row)
	}
	report.Order = "most passes, fewest errors, "
	switch {
	case !useCost:
		report.Order += "agent time (cost skipped due to incomplete estimates)"
	case preferLatency:
		report.Order += "agent time, estimated cost"
	default:
		report.Order += "estimated cost, agent time"
	}
	report.Order += ", model ID"
	slices.SortFunc(report.Ranked, func(a, b ModelResult) int {
		latency := cmp.Compare(a.Duration, b.Duration)
		price := 0
		if useCost {
			price = cmp.Compare(*a.CostUSD, *b.CostUSD)
		}
		if preferLatency {
			price, latency = latency, price
		}
		return cmp.Or(cmp.Compare(b.Passed, a.Passed), cmp.Compare(a.Errors, b.Errors), price, latency, strings.Compare(a.Model, b.Model))
	})
	if report.Ranked[0].Passed == 0 {
		return Comparison{}, errors.New("no model passed a graded task")
	}
	return report, nil
}
