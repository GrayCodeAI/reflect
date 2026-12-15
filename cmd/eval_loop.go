package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/features/evalloop"
	"github.com/spf13/cobra"
)

type evalLoopOptions struct {
	prompt, model, artifacts, suite string
	tasks, files                    []string
	list, smoke, report, scorecard  bool
	timeout                         time.Duration
}

func newEvalLoopCmd() *cobra.Command {
	var o evalLoopOptions
	cmd := &cobra.Command{
		Use: "loop", Short: "Evaluate the coding agent through the session and tool loop",
		Example: "  reflect eval loop --smoke\n  reflect eval loop --list\n  reflect eval loop --task all --artifacts-dir ./.tmp/eval-results",
		Args:    cobra.NoArgs,
		RunE:    func(cmd *cobra.Command, _ []string) error { return o.run(cmd) },
	}
	f := cmd.Flags()
	f.StringVar(&o.prompt, "prompt", "", "Run an ungraded prompt in a fresh workspace")
	f.StringVar(&o.model, "model", "", "Model to evaluate (defaults to the selected model)")
	f.StringSliceVar(&o.tasks, "task", nil, "Coding task IDs, or all")
	f.StringArrayVar(&o.files, "task-file", nil, "Load an additional JSON task definition (repeatable)")
	f.BoolVar(&o.list, "list", false, "List available coding tasks")
	f.BoolVar(&o.smoke, "smoke", false, "Run normalize-label with a deterministic scripted client")
	f.BoolVar(&o.report, "report", false, "Print a comparison of agent runs before the JSON report")
	f.BoolVar(&o.scorecard, "scorecard", false, "Print a Markdown aggregate scorecard before the JSON report")
	f.StringVar(&o.artifacts, "artifacts-dir", "", "Parent directory for unique run directories (default: system temp)")
	f.StringVar(&o.suite, "suite", "single", "Benchmark suite: single|spec|clarify|all")
	f.DurationVar(&o.timeout, "timeout", 2*time.Minute, "Deadline per task, including grading")
	cmd.MarkFlagsMutuallyExclusive("prompt", "task", "smoke", "list")
	return cmd
}

type evalLoopSummary struct {
	Artifacts string `json:"artifacts_dir"`
	// Cases is the size of the loaded catalog (built-in plus any
	// --task-file cases) before selection; Requested is the number of
	// trials this invocation runs.
	Cases     int              `json:"cases"`
	Requested int              `json:"requested"`
	Passed    int              `json:"passed"`
	Failed    int              `json:"failed"`
	Errors    int              `json:"errors"`
	Trials    []evalloop.Trial `json:"trials"`
	// Results is the publishable results-table file (results.md) written
	// alongside summary.json, with model/config pinned per trial.
	Results   string              `json:"results_path,omitempty"`
	Scorecard *evalloop.Scorecard `json:"scorecard,omitempty"`
}

func (o evalLoopOptions) run(cmd *cobra.Command) error {
	suite := strings.ToLower(strings.TrimSpace(o.suite))
	if suite == "" {
		suite = "single"
	}
	if suite != "single" && suite != "spec" && suite != "clarify" && suite != "all" {
		return fmt.Errorf("unknown --suite %q (want single|spec|clarify|all)", o.suite)
	}

	var singleCases []evalloop.Case
	var specCases []evalloop.SpecEvalCase
	var err error
	if suite == "single" || suite == "all" {
		singleFiles := o.files
		if suite == "all" {
			singleFiles = nil
		}
		singleCases, err = evalloop.LoadCases(singleFiles)
		if err != nil {
			return err
		}
	}
	if suite == "spec" || suite == "clarify" || suite == "all" {
		var specFiles []string
		if suite == "all" {
			specFiles = nil
		} else {
			specFiles = o.files
		}
		specCases, err = evalloop.LoadSpecCases(specFiles, suite)
		if err != nil {
			return err
		}
	}
	totalCases := len(singleCases) + len(specCases)

	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	if o.list {
		for _, c := range singleCases {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", c.ID, c.Prompt); err != nil {
				return err
			}
		}
		for _, sc := range specCases {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t[%s]\t%s\n", sc.ID, sc.Suite, sc.Prompt); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "# %d cases\n", totalCases); err != nil {
			return err
		}
		return nil
	}
	if o.timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	if o.smoke {
		if o.model != "" {
			return errors.New("--smoke uses the scripted client and supplies its own model")
		}
		o.tasks = []string{"normalize-label"}
	}

	selectedSingle, selectedSpec, err := selectSuiteCases(singleCases, specCases, o.tasks)
	if err != nil {
		return err
	}
	type evalItem struct {
		single *evalloop.Case
		spec   *evalloop.SpecEvalCase
	}
	var items []evalItem
	for i := range selectedSingle {
		items = append(items, evalItem{single: &selectedSingle[i]})
	}
	for i := range selectedSpec {
		items = append(items, evalItem{spec: &selectedSpec[i]})
	}
	if len(items) == 0 {
		if strings.TrimSpace(o.prompt) == "" {
			return errors.New("specify --task, --smoke, --list or --prompt")
		}
		items = append(items, evalItem{})
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	var harness *evalloop.TrialHarness
	if !o.smoke {
		plan, err := activeHarnessPlan()
		if err != nil {
			return err
		}
		harness = &evalloop.TrialHarness{Plan: plan, BuildPrompt: func(ctx context.Context, workspace string) (string, error) {
			input := engine.PromptContext{Workspace: workspace, Evaluation: true}
			return buildSelectedSystemPrompt(ctx, plan, input, func() string { return evalloop.DefaultConfig().SystemPrompt })
		}, Mount: func(s *engine.Session) error {
			if err := applySessionHarness(s, plan); err != nil {
				return err
			}
			if plan.Choice("model") != "model.relay" && o.model != "" && o.model != s.Model() {
				return fmt.Errorf("%s supplies model %q, conflicting with --model %q", plan.Choice("model"), s.Model(), o.model)
			}
			return nil
		}}
	}
	client, providerID, modelID, err := o.backend(ctx, harness)
	if err != nil {
		return err
	}
	if o.artifacts != "" {
		if err := os.MkdirAll(o.artifacts, 0o700); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp(o.artifacts, "reflect-eval-*")
	if err != nil {
		return err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	summary := evalLoopSummary{Artifacts: dir, Cases: totalCases, Requested: len(items)}
	for _, item := range items {
		trialCtx, cancel := context.WithTimeout(ctx, o.timeout)
		var (
			t   evalloop.Trial
			err error
		)
		if item.spec != nil {
			t, err = evalloop.RunSpecTrial(trialCtx, client, providerID, modelID, *item.spec, dir, harness)
		} else {
			t, err = evalloop.RunTrial(trialCtx, client, providerID, modelID, o.prompt, item.single, dir, harness)
		}
		cancel()
		if err != nil {
			return fmt.Errorf("eval artifacts in %s: %w", dir, err)
		}
		summary.Trials = append(summary.Trials, t)
		switch t.Status {
		case "passed":
			summary.Passed++
		case "failed":
			summary.Failed++
		case "error":
			summary.Errors++
		}
		if ctx.Err() != nil {
			break
		}
	}
	commit := buildCommit()
	if len(summary.Trials) > 0 {
		sc := evalloop.BuildScorecard(summary.Trials, commit)
		summary.Scorecard = &sc
	}
	summary.Results = filepath.Join(dir, "results.md")
	if err := evalloop.WriteResultsTable(summary.Results, summary.Trials, commit); err != nil {
		return err
	}
	if err := evalloop.SaveJSON(filepath.Join(dir, "summary.json"), summary); err != nil {
		return err
	}
	if o.scorecard && summary.Scorecard != nil {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), evalloop.FormatScorecardMarkdown(*summary.Scorecard)); err != nil {
			return err
		}
	}
	if o.report {
		results := make([]evalloop.Result, 0, len(summary.Trials))
		for _, t := range summary.Trials {
			d, _ := time.ParseDuration(t.Duration)
			results = append(results, evalloop.Result{Model: t.Model, Provider: t.Provider, Output: t.Output, TokensUsed: t.TokensUsed, CostUSD: t.CostUSD, Duration: d, ReproHash: t.ReproHash})
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), evalloop.FormatComparison(evalloop.Compare(results))); err != nil {
			return err
		}
	}
	if o.prompt != "" {
		// Keep the single-prompt JSON contract.
		err = enc.Encode(summary.Trials[0])
	} else {
		err = enc.Encode(summary)
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if summary.Errors+summary.Failed > 0 {
		return fmt.Errorf("evaluation finished with %d failed and %d errored trials (artifacts in %s)", summary.Failed, summary.Errors, dir)
	}
	return nil
}

// buildCommit returns the VCS revision embedded in the binary, if any, for
// the results.md header pin. Source builds without VCS info report "unknown"
// rather than guessing a commit.
func buildCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && s.Value != "" {
			if len(s.Value) > 12 {
				return s.Value[:12]
			}
			return s.Value
		}
	}
	return "unknown"
}

func (o evalLoopOptions) backend(ctx context.Context, harness *evalloop.TrialHarness) (engine.ChatClient, string, string, error) {
	if o.smoke {
		return evalloop.NewScriptedClient(), "scripted", "normalize-label-v1", nil
	}
	if harness.Plan.Choice("model") != "model.relay" {
		return customHarnessBackend(harness.Plan)
	}
	settings, err := loadEffectiveSettings()
	if err != nil {
		return nil, "", "", err
	}
	gw, err := reflectconfig.NewRelayEngineForSettings(settings)
	if err != nil {
		return nil, "", "", err
	}
	selection := gw.EffectiveSelection(ctx, reflectconfig.SelectionOptions{
		ProviderOverride: firstNonEmptyTrimmed(provider, settings.Provider),
		ModelOverride:    firstNonEmptyTrimmed(o.model, model, settings.Model),
	})
	if selection.Provider == "" || selection.Model == "" {
		return nil, "", "", errors.New("select a provider and model for a live evaluation, or use --smoke")
	}
	return gw.ChatClient(), selection.Provider, selection.Model, nil
}

func selectSuiteCases(singleCases []evalloop.Case, specCases []evalloop.SpecEvalCase, taskIDs []string) ([]evalloop.Case, []evalloop.SpecEvalCase, error) {
	if len(taskIDs) == 0 {
		return nil, nil, nil
	}
	for _, id := range taskIDs {
		if id == "all" {
			return append([]evalloop.Case(nil), singleCases...), append([]evalloop.SpecEvalCase(nil), specCases...), nil
		}
	}
	singleByID := make(map[string]evalloop.Case, len(singleCases))
	for _, c := range singleCases {
		singleByID[c.ID] = c
	}
	specByID := make(map[string]evalloop.SpecEvalCase, len(specCases))
	for _, sc := range specCases {
		specByID[sc.ID] = sc
	}
	var outSingle []evalloop.Case
	var outSpec []evalloop.SpecEvalCase
	for _, id := range taskIDs {
		if c, ok := singleByID[id]; ok {
			outSingle = append(outSingle, c)
			continue
		}
		if sc, ok := specByID[id]; ok {
			outSpec = append(outSpec, sc)
			continue
		}
		return nil, nil, fmt.Errorf("unknown eval task %q", id)
	}
	return outSingle, outSpec, nil
}
