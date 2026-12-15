package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/multiworkspace"
	"github.com/spf13/cobra"
)

var workspaceCmd = &cobra.Command{
	Use:   "workspace",
	Short: "Manage coordinated multi-repo Reflect workspaces (.reflect/workspace.json)",
}

var workspaceInitCmd = &cobra.Command{
	Use:   "init [name]",
	Short: "Discover sibling git repositories and write .reflect/workspace.json",
	RunE: func(cmd *cobra.Command, args []string) error {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		name := ""
		if len(args) > 0 {
			name = args[0]
		}
		manifest, err := multiworkspace.DiscoverRepos(cwd, name)
		if err != nil {
			return err
		}
		if err := multiworkspace.SaveManifest(cwd, manifest); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Initialized multi-repo workspace %q (%d repos) at %s\n",
			manifest.Name, len(manifest.Repos), multiworkspace.ManifestRelPath)
		return nil
	},
}

var workspaceStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Inspect git branch and cleanliness across all repositories in .reflect/workspace.json",
	RunE: func(cmd *cobra.Command, _ []string) error {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		manifest, err := multiworkspace.LoadManifest(cwd)
		if err != nil {
			return err
		}
		coord, err := multiworkspace.NewCoordinator(cwd, manifest)
		if err != nil {
			return err
		}
		statuses := coord.Status(cmd.Context())
		if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
			b, err := json.MarshalIndent(statuses, "", "  ")
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(b))
			return err
		}
		for _, st := range statuses {
			state := "clean"
			if st.Err != "" {
				state = "error: " + st.Err
			} else if !st.Clean {
				state = fmt.Sprintf("dirty (%d files)", st.DirtyFiles)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-20s %-24s %s\n", st.Alias, st.Branch, state)
		}
		return nil
	},
}

var workspaceBranchCmd = &cobra.Command{
	Use:   "branch <branch-name>",
	Short: "Atomically create coordinated git worktrees across every repo in the workspace",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		manifest, err := multiworkspace.LoadManifest(cwd)
		if err != nil {
			return err
		}
		coord, err := multiworkspace.NewCoordinator(cwd, manifest)
		if err != nil {
			return err
		}
		txn, err := coord.CreateTransaction(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		statuses := multiworkspace.TransactionStatus(cmd.Context(), txn)
		b, err := json.MarshalIndent(map[string]interface{}{
			"transaction": txn,
			"status":      statuses,
		}, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), string(b))
		return err
	},
}

type workspaceSlashSubcommand struct{}

func (w *workspaceSlashSubcommand) Name() string        { return "workspace" }
func (w *workspaceSlashSubcommand) Aliases() []string   { return []string{"ws"} }
func (w *workspaceSlashSubcommand) Description() string { return "inspect or initialize coordinated multi-repo workspace" }
func (w *workspaceSlashSubcommand) Usage() string       { return "[init [name] | status]" }

func (w *workspaceSlashSubcommand) Handle(m *chatModel, args []string, _ string) (tea.Model, tea.Cmd) {
	cwd, err := os.Getwd()
	if err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
		return m, nil
	}
	sub := "status"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "init":
		name := ""
		if len(args) > 1 {
			name = args[1]
		}
		manifest, err := multiworkspace.DiscoverRepos(cwd, name)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		if err := multiworkspace.SaveManifest(cwd, manifest); err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		m.messages = append(m.messages, displayMsg{
			role:    "system",
			content: fmt.Sprintf("Initialized multi-repo workspace %q (%d repos) at %s", manifest.Name, len(manifest.Repos), multiworkspace.ManifestRelPath),
		})
	default:
		manifest, err := multiworkspace.LoadManifest(cwd)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "system", content: "No .reflect/workspace.json found. Run /workspace init to create one."})
			return m, nil
		}
		coord, err := multiworkspace.NewCoordinator(cwd, manifest)
		if err != nil {
			m.messages = append(m.messages, displayMsg{role: "error", content: err.Error()})
			return m, nil
		}
		statuses := coord.Status(context.Background())
		var lines []string
		lines = append(lines, fmt.Sprintf("Workspace %q (%d repos):", manifest.Name, len(statuses)))
		for _, st := range statuses {
			state := "clean"
			if !st.Clean {
				state = fmt.Sprintf("%d dirty", st.DirtyFiles)
			}
			lines = append(lines, fmt.Sprintf("  - %s [%s] (%s)", st.Alias, st.Branch, state))
		}
		m.messages = append(m.messages, displayMsg{role: "system", content: strings.Join(lines, "\n")})
	}
	return m, nil
}

func init() {
	workspaceStatusCmd.Flags().Bool("json", false, "Output status as JSON")
	workspaceCmd.AddCommand(workspaceInitCmd, workspaceStatusCmd, workspaceBranchCmd)
	rootCmd.AddCommand(workspaceCmd)
	subcommandRegistry.Register(&workspaceSlashSubcommand{})
}
