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
	prompt, model, artifacts string
	tasks, files             []string
	list, smoke, report      bool
	timeout                  time.Duration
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
	f.StringVar(&o.artifacts, "artifacts-dir", "", "Parent directory for unique run directories (default: system temp)")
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
	Results string `json:"results_path,omitempty"`
}

func (o evalLoopOptions) run(cmd *cobra.Command) error {
	cases, err := evalloop.LoadCases(o.files)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	if o.list {
		for _, c := range cases {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", c.ID, c.Prompt); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "# %d cases\n", len(cases)); err != nil {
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
	selected, err := evalloop.SelectCases(cases, o.tasks)
	if err != nil {
		return err
	}
	var trials []*evalloop.Case
	for i := range selected {
		trials = append(trials, &selected[i])
	}
	if len(trials) == 0 {
		if strings.TrimSpace(o.prompt) == "" {
			return errors.New("specify --task, --smoke, --list or --prompt")
		}
		trials = append(trials, nil)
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
	summary := evalLoopSummary{Artifacts: dir, Cases: len(cases), Requested: len(trials)}
	for _, c := range trials {
		trialCtx, cancel := context.WithTimeout(ctx, o.timeout)
		t, err := evalloop.RunTrial(trialCtx, client, providerID, modelID, o.prompt, c, dir, harness)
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
	summary.Results = filepath.Join(dir, "results.md")
	if err := evalloop.WriteResultsTable(summary.Results, summary.Trials, buildCommit()); err != nil {
		return err
	}
	if err := evalloop.SaveJSON(filepath.Join(dir, "summary.json"), summary); err != nil {
		return err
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
