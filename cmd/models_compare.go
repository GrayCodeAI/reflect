package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/smartrouting"
	"github.com/spf13/cobra"
)

const preferLatencyHelp = "Break quality and reliability ties by lower agent time before estimated cost"

func init() {
	modelsCmd.AddCommand(newModelsCompareCommand())
	execCmd.Flags().StringArray("auto-model", nil, "Choose the model from matched eval loop summary.json files (repeat for each model)")
	execCmd.Flags().Bool("prefer-latency", false, preferLatencyHelp+" (requires --auto-model)")
}

func newModelsCompareCommand() *cobra.Command {
	var asJSON, preferLatency bool
	cmd := &cobra.Command{
		Use:   "compare SUMMARY.json SUMMARY.json [SUMMARY.json...]",
		Short: "Compare graded eval runs offline and explain automatic model selection",
		Example: `  reflect eval loop --task all --model MODEL_A --artifacts-dir ./runs
  reflect eval loop --task all --model MODEL_B --artifacts-dir ./runs
  reflect models compare ./runs/*/summary.json
  reflect exec --auto-model A/summary.json --auto-model B/summary.json "Fix this failing test"`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			comparison, err := smartrouting.CompareFiles(args, preferLatency)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(comparison)
			}
			cmd.Printf("Selected %s\n", comparison.Explanation())
			for i, row := range comparison.Ranked {
				cmd.Printf("%d. %s   %d/%d passed   %d errors   %s   %s\n", i+1, row.Model, row.Passed, comparison.Tasks, row.Errors, row.Duration, row.Cost())
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the ranked comparison as JSON")
	cmd.Flags().BoolVar(&preferLatency, "prefer-latency", false, preferLatencyHelp)
	return cmd
}

// Read evidence before exec changes into a worktree. These paths are supplied
// by the user, never by project settings or a model.
func execComparison(cmd *cobra.Command, backend, recipeChoice string) (*smartrouting.Comparison, error) {
	if !cmd.Flags().Changed("auto-model") {
		if cmd.Flags().Changed("prefer-latency") {
			return nil, errors.New("--prefer-latency requires --auto-model")
		}
		return nil, nil
	}
	if execModel != "" || model != "" || recipeChoice != "" {
		return nil, errors.New("--auto-model conflicts with an explicit model")
	}
	if backend != "model.relay" || execFanout > 1 || execFanoutApply != "" || execSessionID != "" || resumeID != "" || continueFlag || forkSessionFlag || sessionIDFlag != "" {
		return nil, errors.New("--auto-model requires a fresh, single Relay session")
	}
	paths, err := cmd.Flags().GetStringArray("auto-model")
	if err != nil {
		return nil, err
	}
	preferLatency, err := cmd.Flags().GetBool("prefer-latency")
	if err != nil {
		return nil, err
	}
	report, err := smartrouting.CompareFiles(paths, preferLatency)
	if err != nil {
		return nil, err
	}
	return &report, nil
}

// Relay v1.2 can automatically fall back across deployments of a built-in
// model. Refuse ambiguous routes instead of expanding the set of providers
// that could receive the workspace. Custom gateways use one direct endpoint.
func validateModelRoute(ctx context.Context, settings reflectconfig.Settings, id, chosen string) error {
	gw, err := reflectconfig.NewRelayEngineForSettings(settings)
	if err != nil {
		return err
	}
	custom := isCustomProvider(settings, id)
	configured := false
	for _, g := range gw.Gateways(ctx) {
		if !g.DeploymentConfigured {
			continue
		}
		if gateway.NormalizeProviderID(g.ID) == id {
			configured = true
			continue
		}
		if !custom && g.DeploymentID != "" {
			return errors.New("automatic selection cannot pin a built-in provider with multiple deployments configured; choose --model explicitly")
		}
	}
	if !configured {
		return fmt.Errorf("provider %q is not configured", id)
	}
	if custom {
		for _, p := range settings.CustomProviders {
			if gateway.NormalizeProviderID(p.Name) == id && p.Tools != nil && !*p.Tools {
				return fmt.Errorf("provider %q has tools disabled", id)
			}
		}
		return nil
	}
	models, err := gw.ListModels(ctx, id, false)
	if err != nil {
		return err
	}
	for _, candidate := range models {
		if (candidate.ID == chosen || candidate.CanonicalID == chosen) && slices.Contains(candidate.Capabilities, "tools") {
			return nil
		}
	}
	return fmt.Errorf("model %q is unavailable or lacks verified tool support on %q", chosen, id)
}

func applyModelComparison(ctx context.Context, settings reflectconfig.Settings, sess *engine.Session, report smartrouting.Comparison) error {
	id := gateway.NormalizeProviderID(sess.Provider())
	if report.Provider != id {
		return fmt.Errorf("evaluations used provider %q, active provider is %q", report.Provider, id)
	}
	selected := report.Ranked[0].Model
	if err := validateModelRoute(ctx, settings, id, selected); err != nil {
		return err
	}
	// Hold the evaluated model for all turns of this run, including follow-up
	// tool calls. No persisted model choice or later session is changed.
	sess.LifecycleSvc().SetCascade(nil)
	sess.LifecycleSvc().SetSmartRouting(nil)
	sess.SetModel(selected)
	if sess.Model() != selected {
		return errors.New("the session cannot use the selected model")
	}
	return nil
}
