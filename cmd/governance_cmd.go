package cmd

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/governance"
	"github.com/spf13/cobra"
)

var governancePath string

// governanceCmd exposes the POLICY ∩ PROFILE permission ceiling.
var governanceCmd = &cobra.Command{
	Use:   "governance",
	Short: "Inspect and validate the governance policy ceiling",
	Long: `Governance is the administrator-set POLICY ceiling layered under the
per-session PROFILE (tightest-wins). Tools are permitted only when both
layers allow them.

  reflect governance                    Show the managed policy status
  reflect governance show               Print the effective capability rows
  reflect governance validate <file>    Validate a policy or profile document
  reflect governance explain <tool>     Evaluate a tool against the policy`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runGovernanceStatus(cmd)
	},
}

var governanceShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Print the effective policy capability rows",
	RunE: func(cmd *cobra.Command, args []string) error {
		layer, err := governanceLayerForCLI()
		if err != nil {
			return err
		}
		path := governancePath
		if path == "" {
			path = governance.ManagedPolicyPath()
		}
		cmd.Printf("%s %s\n", auditTint("Governance layer", textMuted), auditTint(fmt.Sprintf("%q (%s)", layer.Name, path), textPrimary))
		cmd.Printf("%s %t\n", auditTint("Fail-closed:", textMuted), layer.FailClosed)
		if len(layer.DeniedTools) > 0 {
			cmd.Printf("%s %s\n", auditTint("Denied tools:", textMuted), auditTint(sortedKeys(layer.DeniedTools), textPrimary))
		}
		if len(layer.DeniedBash) > 0 {
			cmd.Printf("%s %s\n", auditTint("Denied bash patterns:", textMuted), auditTint(strings.Join(layer.DeniedBash, ", "), textPrimary))
		}
		if len(layer.SensitivePaths) > 0 {
			cmd.Printf("%s %s\n", auditTint("Sensitive paths:", textMuted), auditTint(strings.Join(layer.SensitivePaths, ", "), textPrimary))
		}
		if len(layer.Capabilities) == 0 {
			cmd.Println(auditTint("No capability rows.", textMuted))
			return nil
		}
		cmd.Println(auditTint("\nCapabilities:", infoSky))
		for _, cap := range layer.Capabilities {
			pattern := cap.Pattern
			if pattern == "" {
				pattern = "*"
			}
			reason := ""
			if cap.Reason != "" {
				reason = " (" + cap.Reason + ")"
			}
			actionColor := doneGreen
			if cap.Action == governance.ActionDeny {
				actionColor = errorCoral
			}
			cmd.Printf("  %s %-20s %-12s %s\n",
				auditTint(fmt.Sprintf("%-8s", cap.Action), actionColor),
				auditTint(string(cap.Scope), textPrimary),
				auditTint(pattern, textMuted),
				auditTint(reason, textMuted))
		}
		return nil
	},
}

var governanceValidateCmd = &cobra.Command{
	Use:   "validate <file>",
	Short: "Validate a governance policy or profile document",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		layer, err := governance.LoadLayer("policy", args[0])
		if err != nil {
			return err
		}
		cmd.Printf("%s %d capability row(s), fail_closed=%t (%s)\n",
			auditTint("valid:", doneGreen),
			len(layer.Capabilities), layer.FailClosed, auditTint(args[0], textMuted))
		return nil
	},
}

var governanceExplainCmd = &cobra.Command{
	Use:   "explain <tool> [command|file|url]",
	Short: "Evaluate a tool call against the policy and show the decision",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		toolName := args[0]
		summary := strings.Join(args[1:], " ")

		layer, err := governanceLayerForCLI()
		if err != nil {
			return err
		}
		pe := safety.NewPermissionEngine()
		pe.Governance = governance.New()
		pe.Governance.SetPolicy(layer)
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		scopes := governance.ScopesForTool(toolName)
		// The same decision as in a session, which also looks at each command
		// of a line and at the file behind a link.
		dec := pe.GovernanceDecision(safety.ToolCallInfo{Name: toolName, Args: callArguments(toolName, scopes, summary), WorkingDir: cwd})
		scoped := "(ungoverned scope)"
		if len(scopes) > 0 {
			scoped = strings.Join(scopeNames(scopes), ", ")
		}
		verdict := "DENY"
		verdictColor := errorCoral
		if dec.Allowed {
			verdict = "ALLOW"
			verdictColor = doneGreen
		}
		cmd.Printf("%s %s\n", auditTint("tool:", textMuted), auditTint(toolName, textPrimary))
		cmd.Printf("%s %s\n", auditTint("scopes:", textMuted), auditTint(scoped, textPrimary))
		if summary != "" {
			cmd.Printf("%s %s\n", auditTint("summary:", textMuted), auditTint(summary, textPrimary))
		}
		cmd.Printf("%s %s\n", auditTint("decision:", textMuted), auditTint(verdict, verdictColor))
		cmd.Printf("%s %s\n", auditTint("source:", textMuted), auditTint(dec.Source, textPrimary))
		if dec.Scope != "" {
			cmd.Printf("%s %s\n", auditTint("scope hit:", textMuted), auditTint(string(dec.Scope), textPrimary))
		}
		if dec.Rule != "" {
			cmd.Printf("%s %s\n", auditTint("rule:", textMuted), auditTint(dec.Rule, textPrimary))
		}
		if dec.Reason != "" {
			cmd.Printf("%s %s\n", auditTint("reason:", textMuted), auditTint(dec.Reason, textPrimary))
		}
		return nil
	},
}

// callArguments returns the arguments with which a tool runs the command or uses
// the file or address in text.
func callArguments(toolName string, scopes []governance.ScopeName, text string) map[string]any {
	switch {
	case text == "":
		return nil
	case toolName == "Git":
		subcommand, rest, _ := strings.Cut(strings.TrimPrefix(text, "git "), " ")
		args := map[string]any{"subcommand": subcommand}
		for _, arg := range strings.Fields(rest) {
			list, _ := args["args"].([]any)
			args["args"] = append(list, arg)
		}
		return args
	case slices.Contains(scopes, "bash"):
		return map[string]any{"command": text, "input": text, "action": "run"}
	case slices.Contains(scopes, "network"):
		return map[string]any{"url": text}
	}
	return map[string]any{"path": text}
}

func init() {
	governanceShowCmd.Flags().StringVar(&governancePath, "path", "", "policy file to inspect (default: managed policy path)")
	governanceExplainCmd.Flags().StringVar(&governancePath, "path", "", "policy file to evaluate against (default: managed policy path)")
	governanceCmd.AddCommand(governanceShowCmd)
	governanceCmd.AddCommand(governanceValidateCmd)
	governanceCmd.AddCommand(governanceExplainCmd)
	rootCmd.AddCommand(governanceCmd)
}

func runGovernanceStatus(cmd *cobra.Command) error {
	path := governance.ManagedPolicyPath()
	cmd.Printf("%s\n", auditTint("Managed policy path: ", textMuted)+auditTint(path, textPrimary))
	if _, err := os.Stat(path); err != nil {
		cmd.Println(auditTint("Status: not installed (governance is fail-open; no ceiling enforced)", warnAmber))
		return nil
	}
	layer, err := governance.LoadLayer("policy", path)
	if err != nil {
		return fmt.Errorf("managed policy is invalid: %w", err)
	}
	cmd.Printf("%s\n", auditTint(fmt.Sprintf("Status: installed — fail_closed=%t, %d capability row(s), %d denied tool(s)", layer.FailClosed, len(layer.Capabilities), len(layer.DeniedTools)), doneGreen))
	return nil
}

func governanceLayerForCLI() (*governance.Layer, error) {
	path := governancePath
	if path == "" {
		path = governance.ManagedPolicyPath()
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("no governance policy at %s; use --path to point at a policy file", path)
		}
		return nil, err
	}
	return governance.LoadLayer("policy", path)
}

func sortedKeys(m map[string]struct{}) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

func scopeNames(scopes []governance.ScopeName) []string {
	names := make([]string, len(scopes))
	for i, s := range scopes {
		names[i] = string(s)
	}
	return names
}
