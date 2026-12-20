package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/GrayCodeAI/reflect/internal/multiagent/agents"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/spf13/cobra"
)

// agents is the top-level alias for reflect's agent personas:
// `agents` lists, `agents unpack` exports bundled persona
// templates into the user or project agent directory.

var (
	agentsJSON    bool
	agentsForce   bool
	agentsDir     string
	agentsUser    bool
	agentsProject bool
)

var agentsCmd = &cobra.Command{
	Use:   "agents [unpack]",
	Short: "Manage bundled task agents (alias of agent)",
	Long: `Manage task agents:

  reflect agents            list all agents
  reflect agents unpack     export bundled persona templates
  reflect agents unpack --project --force
  reflect agents unpack --dir ./agents

Unpack writes starter personas (reviewer, researcher, fixer) into
the user agent directory by default, or .reflect/agents for
--project. Existing files are kept unless --force.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runAgents,
}

func init() {
	agentsCmd.Flags().BoolVar(&agentsJSON, "json", false, "output agents as JSON")
	agentsCmd.Flags().BoolVarP(&agentsForce, "force", "f", false, "overwrite existing agent files (unpack)")
	agentsCmd.Flags().StringVar(&agentsDir, "dir", "", "output directory (unpack)")
	agentsCmd.Flags().BoolVar(&agentsUser, "user", false, "write to the user agent directory (default)")
	agentsCmd.Flags().BoolVar(&agentsProject, "project", false, "write to ./.reflect/agents")
	rootCmd.AddCommand(agentsCmd)
}

func runAgents(cmd *cobra.Command, args []string) error {
	if len(args) > 0 && args[0] == "unpack" {
		return runAgentsUnpack(cmd)
	}
	if len(args) > 0 {
		return fmt.Errorf("unknown agents action %q (unpack)", args[0])
	}
	return runAgentList(cmd, nil)
}

var bundledAgents = []struct {
	Name, Desc, Model, Prompt string
}{
	{"reviewer", "Code review specialist", "", "You are a code review specialist. Review diffs for correctness, security, and style. Report findings ranked by severity; do not edit code."},
	{"researcher", "Research specialist", "", "You are a research specialist. Investigate the codebase and docs, cite file paths and line numbers, and summarize findings without making changes."},
	{"fixer", "Test-fixing specialist", "", "You are a test-fixing specialist. Reproduce failures, fix the root cause, and re-run the affected tests. Report what changed and why."},
}

func runAgentsUnpack(cmd *cobra.Command) error {
	dir := agentsDir
	switch {
	case dir != "":
		// explicit
	case agentsProject:
		dir = filepath.Join(".", ".reflect", "agents")
	case agentsUser:
		dir = agents.DefaultDir()
	default:
		dir = agents.DefaultDir()
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	written, skipped := 0, 0
	for _, a := range bundledAgents {
		path := filepath.Join(dir, a.Name+".md")
		if _, err := os.Stat(path); err == nil && !agentsForce {
			skipped++
			continue
		}
		model := a.Model
		if model == "" {
			model = "inherit"
		}
		content := fmt.Sprintf("---\nname: %s\ndescription: %s\nmodel: %s\n---\n%s\n", a.Name, a.Desc, model, a.Prompt)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil { // #nosec G306 -- user-facing markdown
			return err
		}
		written++
	}
	if agentsJSON {
		out, _ := json.MarshalIndent(map[string]any{"dir": dir, "written": written, "skipped": skipped}, "", "  ")
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Unpacked %d agent(s) into %s (%d skipped, existing)\n", written, dir, skipped)
	return nil
}

// install is the top-level entry over plugin install:
// local directories install from disk, everything else goes to
// GitHub. This is distinct from `completion install`.
var installJSON bool

var installCmd = &cobra.Command{
	Use:   "install <target...>",
	Short: "Install a plugin from a local directory or GitHub repo",
	Long: `Install a plugin:

  reflect install ./my-plugin
  reflect install owner/repo
  reflect install https://github.com/owner/repo.git

Local directories are installed from disk; anything else is
treated as a GitHub repository.`,
	Args: cobra.MinimumNArgs(1),
	RunE: runInstall,
}

func init() {
	installCmd.Flags().BoolVar(&installJSON, "json", false, "output JSON")
	rootCmd.AddCommand(installCmd)
}

func runInstall(cmd *cobra.Command, args []string) error {
	for _, target := range args {
		if info, err := os.Stat(target); err == nil && info.IsDir() {
			if err := installLocalPlugin(cmd, target); err != nil {
				return err
			}
			continue
		}
		if err := installGitHubPlugin(cmd, target); err != nil {
			return err
		}
	}
	return nil
}

func installLocalPlugin(cmd *cobra.Command, target string) error {
	// Reuse the plugin command's dynamic install path via the same
	// helpers plugin install uses.
	if err := plugin.Install(target); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Installed plugin from %s\n", target)
	return nil
}

func installGitHubPlugin(cmd *cobra.Command, target string) error {
	dm := getDynamicManager()
	if err := dm.InstallFromGitHub(target); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Installed plugin from %s\n", target)
	return nil
}
