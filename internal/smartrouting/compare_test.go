package smartrouting

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func evaluation(model string, cost float64, duration string) Evaluation {
	return Evaluation{Requested: 2, Passed: 1, Failed: 1, Trials: []Trial{
		{Task: "one", Hash: strings.Repeat("1", 64), Provider: "gateway", Model: model, Status: "passed", Duration: duration, CostUSD: cost, PriceKnown: true},
		{Task: "two", Hash: strings.Repeat("2", 64), Provider: "gateway", Model: model, Status: "failed", Duration: duration, CostUSD: cost, PriceKnown: true},
	}}
}

func TestCompareMatchedRuns(t *testing.T) {
	for _, tt := range []struct {
		name          string
		want          string
		preferLatency bool
		change        func(*Evaluation)
	}{
		{"cost", "small", false, nil},
		{"speed", "fast", true, nil},
		{"quality before cost", "fast", false, func(run *Evaluation) { run.Trials[1].Status = "passed"; run.Passed++; run.Failed-- }},
		{"errors before latency", "small", true, func(run *Evaluation) { run.Trials[1].Status = "error"; run.Errors++; run.Failed-- }},
		{"missing price disables cost", "fast", false, func(run *Evaluation) { run.Trials[0].PriceKnown = false }},
		{"estimated tokens disable cost", "fast", false, func(run *Evaluation) { run.Trials[0].TokensEstimated = true }},
		{"stable lexical tie", "fast", false, func(run *Evaluation) { *run = evaluation("fast", 1, "2s") }},
		{"report order does not matter", "small", false, func(run *Evaluation) { run.Trials[0], run.Trials[1] = run.Trials[1], run.Trials[0] }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, b := evaluation("small", 1, "2s"), evaluation("fast", 2, "1s")
			if tt.change != nil {
				tt.change(&b)
			}
			for _, runs := range [][]Evaluation{{a, b}, {b, a}} {
				report, err := compare(runs, tt.preferLatency)
				if err != nil || report.Ranked[0].Model != tt.want {
					t.Fatalf("report = %+v, err=%v", report, err)
				}
			}
		})
	}
}

func TestComparisonRejectsUnusableEvidence(t *testing.T) {
	for name, change := range map[string]func(*Evaluation){
		"incomplete":         func(run *Evaluation) { run.Requested++ },
		"wrong count":        func(run *Evaluation) { run.Passed++ },
		"ungraded":           func(run *Evaluation) { run.Trials[1].Status = "completed" },
		"negative cost":      func(run *Evaluation) { run.Trials[0].CostUSD = -1 },
		"nonfinite cost":     func(run *Evaluation) { run.Trials[0].CostUSD = math.NaN() },
		"invalid latency":    func(run *Evaluation) { run.Trials[0].Duration = "0s" },
		"different provider": func(run *Evaluation) { run.Trials[0].Provider = "other"; run.Trials[1].Provider = "other" },
		"mixed provider":     func(run *Evaluation) { run.Trials[1].Provider = "other" },
		"different revision": func(run *Evaluation) { run.Scorecard.Commit = "other" },
		"mixed model":        func(run *Evaluation) { run.Trials[1].Model = "other" },
		"duplicate model":    func(run *Evaluation) { *run = evaluation("a", 2, "1s") },
		"terminal escape":    func(run *Evaluation) { *run = evaluation("evil\x1b[31m", 2, "1s") },
		"duplicate task":     func(run *Evaluation) { run.Trials[1].Task = "one" },
		"changed hash":       func(run *Evaluation) { run.Trials[1].Hash = strings.Repeat("a", 64) },
		"missing digest":     func(run *Evaluation) { run.Trials[1].Hash = "" },
	} {
		t.Run(name, func(t *testing.T) {
			a, b := evaluation("a", 1, "2s"), evaluation("b", 2, "1s")
			change(&b)
			if _, err := compare([]Evaluation{a, b}, false); err == nil {
				t.Fatal("accepted unreliable evidence")
			}
		})
	}
	a, b := evaluation("a", 1, "2s"), evaluation("b", 2, "1s")
	for _, r := range []*Evaluation{&a, &b} {
		r.Passed = 0
		r.Failed = 2
		r.Trials[0].Status = "failed"
	}
	if _, err := compare([]Evaluation{a, b}, false); err == nil {
		t.Fatal("selected a model with no passing tasks")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "summary.json")
	if err := os.WriteFile(path, []byte("{}{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]string{{path}, {path, path}, {dir, path}} {
		if _, err := CompareFiles(paths, false); err == nil {
			t.Fatalf("accepted %v", paths)
		}
	}
}
