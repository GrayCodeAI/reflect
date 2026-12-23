package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/onboarding"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/session"
	internaltheme "github.com/GrayCodeAI/reflect/internal/theme"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/update"
	"github.com/spf13/cobra"
)

var (
	version                    string
	buildDate                  string
	model                      string
	provider                   string
	promptFlag                 string
	printMode                  bool
	versionFlag                bool
	outputFormat               string
	printMarkdown              bool
	outputFields               string
	inputFormat                string
	noSessionPersistence       bool
	resumeID                   string
	continueFlag               bool
	forkSessionFlag            bool
	sessionIDFlag              string
	settingsFlag               string
	addDirs                    []string
	mcpServers                 []string
	toolsFlag                  []string
	toolsFlagSet               bool
	allowedToolsFlag           []string
	disallowedToolsFlag        []string
	dangerouslySkipPermissions bool
	dryRunFlag                 bool
	maxTurns                   int
	maxBudgetUSD               float64
	systemPromptFlag           string
	systemPromptFile           string
	appendSystemPromptFlag     string
	appendSystemPromptFile     string
	autoCommitFlag             bool
	watchFlag                  bool
	repoMapFlag                bool
	mapTokensFlag              int
	replFlag                   bool
	timeout                    time.Duration
	teachMode                  bool
	teachDepth                 int
	autoSkillFlag              bool
	recoverFlag                bool
	startupProfileFlag         bool
	preflightLiveFlag          bool
	quietFlag                  bool
	cwdFlag                    string
	envKeysFlag                bool
)

var (
	recoverEnsureCatalogBeforeAgent = ensureCatalogBeforeAgent
	recoverRunChat                  = runChat
)

// SetVersion sets the version string from main.
func SetVersion(v string) {
	version = v
}

// SetBuildDate sets the build date from main.
func SetBuildDate(d string) {
	buildDate = d
}

func registeredProviderCount() int {
	return reflectconfig.RegisteredProviderCount()
}

var rootCmd = &cobra.Command{
	Use:   "reflect [prompt]",
	Short: "AI coding agent powered by relay",
	Long: fmt.Sprintf(`reflect is an AI coding agent that reads, writes, and runs code in your terminal.

It connects to %d first-class LLM providers through relay, executes tools (file I/O, shell,
git, web search), and manages sessions — all from a keyboard-driven TUI or
headless mode for scripts and CI.

Quick orientation:
  reflect                     Start interactive TUI
  reflect -p "prompt"         One-shot: send prompt, print response, exit
  reflect exec "task"         Autonomous multi-turn execution
  reflect work <ticket-id>    Implement a Resolve ticket with verification
  reflect factory status      Inspect tickets and linked evidence
  reflect path                Check environment readiness
  reflect doctor              Run diagnostics
  reflect config              Manage settings and credentials

API keys are stored in the OS keychain (macOS Keychain / Linux keyring).
Run reflect and use /config to set up your first provider.`, registeredProviderCount()),
	Example: `  reflect
  reflect -p "explain this repo"
  reflect exec "fix failing tests"
  reflect preflight
  reflect path`,
	Args:          cobra.ArbitraryArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	// --cwd is a persistent flag, so apply it before any subcommand runs —
	// not just the bare root command. This keeps `reflect --cwd X <sub>` working
	// and validates the path once, early.
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		slog.SetDefault(slog.New(terminalLog{out: cmd.ErrOrStderr()}))
		// Composition root: wire env-gated media/STT backends before any
		// subcommand builds its tool catalog or session. No-op unless
		// REFLECT_MEDIA=1 / REFLECT_STT=1 (see cmd/media_backends.go). This
		// hook is inherited by every subcommand, including daemon start.
		wireOptionalMediaBackends()
		if envKeysFlag {
			// Also for the daemon and other copies of Reflect it starts.
			if err := os.Setenv(reflectconfig.EnvKeysVar, "1"); err != nil {
				return err
			}
		}
		if os.Getenv(reflectconfig.EnvKeysVar) == "1" {
			reflectconfig.UseEnvironmentKeys()
		}
		reflectconfig.UseOllama(cmd.Context())
		if err := applyCwdFlag(); err != nil {
			return err
		}
		return prepareHarness(cmd)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		if dumpHarness {
			return printHarnessPlan(cmd)
		}
		if versionFlag {
			cmd.Println(versionLine())
			return nil
		}
		toolsFlagSet = cmd.Flags().Changed("tools")
		if err := validateRootFlags(); err != nil {
			return usageError(err)
		}
		if err := reflectconfig.SetRunOverride(settingsFlag); err != nil {
			return fmt.Errorf("--settings: %w", err)
		}
		if dangerouslySkipPermissions {
			if err := confirmDangerousSkipPermissions(); err != nil {
				return err
			}
		}

		if handled, err := runProfileApplication(cmd, args); handled || err != nil {
			return err
		}
		if promptFlag == "" && len(args) > 0 {
			promptFlag = strings.Join(args, " ")
		}

		if settings, err := loadEffectiveSettings(); err == nil {
			if !replFlag && settings.ReplMode != nil && *settings.ReplMode {
				replFlag = true
			}
			// Load user/project custom themes, then apply the saved theme.
			_, _ = internaltheme.LoadCustomThemes("")
			if settings.Theme != "" {
				ApplyTheme(settings.Theme)
			}
		}

		if printMode || promptFlag != "" || inputFormat == "stream-json" || replFlag || watchFlag {
			if promptFlag == "" && !replFlag && !watchFlag {
				stdinPrompt, err := readPromptFromStdin(inputFormat)
				if err != nil {
					return err
				}
				promptFlag = stdinPrompt
			}
			if promptFlag == "" && !replFlag && !watchFlag {
				return fmt.Errorf("prompt required in print mode")
			}
			if err := ensureCatalogBeforeAgent(context.Background(), true); err != nil {
				return err
			}
			// A project's hooks may guard what Reflect does in it. Nobody may be
			// watching here, so don't run without them in a folder that isn't
			// trusted. A project that has none runs as it would anyway.
			if title, detail := engine.WithheldNote(""); title != "" {
				return fmt.Errorf("cannot start: %s\n%s", strings.ToLower(title[:1])+title[1:], detail)
			}
			if replFlag {
				return runRepl()
			}
			if watchFlag {
				return runWatch(promptFlag)
			}
			return runPrint(promptFlag)
		}

		// Auto-skill: analyze project and install matching skills.
		if autoSkillFlag {
			cwd, _ := os.Getwd()
			msg, _ := plugin.RunAutoSkill(cwd)
			if msg != "" {
				fmt.Println(msg)
			}
		}

		// Recovery: scan for interrupted sessions before launching TUI.
		if recoverFlag {
			candidates := session.ScanForRecovery()
			if len(candidates) > 0 {
				// Auto-resume the most recent interrupted session
				c := candidates[0]
				fmt.Printf("%s\n", auditTint("Found interrupted session ", warnAmber)+auditTint(c.SessionID, textPrimary)+auditTint(fmt.Sprintf(" (%s, %d msgs)", c.Interruption, c.MessageCount), textMuted))
				resumeID = c.SessionID
			} else {
				fmt.Println(auditTint("No session was interrupted. This is a new one; --continue opens the latest.", textMuted))
			}
		}

		if err := ensureCatalogBeforeAgent(context.Background(), false); err != nil {
			return err
		}

		// Launch the TUI even when the folder is untrusted. Project-scoped hooks,
		// MCP servers, and specialists remain blocked by their own trust gates;
		// refusing to open the chat makes the security control look like a broken
		// CLI instead of a clearly visible restricted mode.
		if tr := engine.ProjectTrust(""); tr.Blocked && isInteractiveTerminal() {
			promptForInteractiveFolderTrust(os.Stdin, os.Stderr, tr, func() error {
				return engine.TrustProject("", "user approved at interactive startup")
			})
		}
		return runChat()
	},
}

func init() {
	rootCmd.Flags().StringVarP(&model, "model", "m", "", "model to use (reflect models list shows them)")
	rootCmd.Flags().BoolVarP(&printMode, "print", "p", false, "print response and exit")
	rootCmd.Flags().StringVar(&promptFlag, "prompt", "", "send a single prompt and exit (legacy alias for --print)")
	rootCmd.Flags().StringVar(&outputFormat, "output-format", "text", `output format for --print: "text", "json", "stream-json", or "transcript"`)
	rootCmd.Flags().BoolVar(&printMarkdown, "markdown", false, `render --print text output as styled markdown (needs color; ignored for json/stream-json)`)
	rootCmd.Flags().StringVar(&outputFields, "output-fields", "", `comma-separated field whitelist for --output-format json (e.g. "result,session_id")`)
	rootCmd.Flags().StringVar(&inputFormat, "input-format", "text", `input format for --print: "text" or "stream-json"`)
	rootCmd.Flags().BoolVar(&noSessionPersistence, "no-session-persistence", false, "disable session persistence in print mode")
	rootCmd.Flags().StringVar(&provider, "provider", "", "LLM provider (anthropic, openai, gemini, etc.)")
	rootCmd.Flags().StringVarP(&resumeID, "resume", "r", "", "resume a saved session by ID")
	rootCmd.Flags().BoolVarP(&continueFlag, "continue", "c", false, "continue the most recent conversation in the current directory")
	rootCmd.Flags().BoolVar(&forkSessionFlag, "fork-session", false, "when resuming, create a new session ID instead of reusing the original")
	rootCmd.Flags().StringVar(&sessionIDFlag, "session-id", "", "use a specific session ID for the conversation")
	rootCmd.Flags().StringVar(&settingsFlag, "settings", "", "path to a settings JSON file or a JSON string to load for this session")
	rootCmd.Flags().StringArrayVar(&addDirs, "add-dir", nil, "additional directories to include in session context")
	rootCmd.Flags().StringArrayVar(&mcpServers, "mcp", nil, "MCP server command")
	rootCmd.Flags().StringArrayVar(&toolsFlag, "tools", nil, `available tools: "" disables all tools, "default" enables all, or names like "Bash,Edit,Read"`)
	rootCmd.Flags().StringArrayVar(&allowedToolsFlag, "allowed-tools", nil, `comma or space-separated tool permission rules to allow (e.g. "Bash(git:*) Edit")`)
	rootCmd.Flags().StringArrayVar(&disallowedToolsFlag, "disallowed-tools", nil, `comma or space-separated tool permission rules to deny (e.g. "Bash(git:*) Edit")`)
	rootCmd.Flags().BoolVar(&dangerouslySkipPermissions, "dangerously-skip-permissions", false, "skip normal permission prompts (hooks, spec gates, and dry-run still apply)")
	rootCmd.Flags().BoolVar(&dryRunFlag, "dry-run", false, "deny every tool call unconditionally (preview only, nothing executes)")
	rootCmd.Flags().IntVar(&maxTurns, "max-turns", 0, "maximum number of agentic turns in non-interactive mode")
	rootCmd.Flags().Float64Var(&maxBudgetUSD, "max-budget-usd", 0, "maximum estimated API spend in USD")
	rootCmd.PersistentFlags().StringVar(&systemPromptFlag, "system-prompt", "", "system prompt to use for the session")
	rootCmd.PersistentFlags().StringVar(&systemPromptFile, "system-prompt-file", "", "read system prompt from a file")
	rootCmd.PersistentFlags().StringVar(&appendSystemPromptFlag, "append-system-prompt", "", "append text to the default or custom system prompt")
	rootCmd.PersistentFlags().StringVar(&appendSystemPromptFile, "append-system-prompt-file", "", "read text from a file and append it to the system prompt")
	rootCmd.Flags().BoolVar(&autoCommitFlag, "auto-commit", false, "auto-commit file changes made by Write and Edit tools")
	rootCmd.Flags().BoolVar(&watchFlag, "watch", false, "watch the working directory for file changes and re-run on changes")
	rootCmd.Flags().BoolVar(&repoMapFlag, "repo-map", false, "inject an AST-ranked repository map (Aider-style) into the system prompt")
	rootCmd.Flags().IntVar(&mapTokensFlag, "map-tokens", 1024, "token budget for the --repo-map overview")
	rootCmd.Flags().BoolVar(&replFlag, "repl", false, "start interactive REPL mode (like aider) for multi-turn conversation without TUI")
	rootCmd.Flags().StringVar(&recordPath, "record", "", "record interactive REPL output to an fxtape file (fx --record parity)")
	rootCmd.Flags().DurationVar(&timeout, "timeout", 0, "time budget for the operation (e.g., 2m, 5m, 1h)")
	// Flags that never did anything. Scripts may still name them.
	rootCmd.Flags().Bool("showcase", false, "")
	rootCmd.Flags().Int("power", 0, "")
	rootCmd.Flags().Bool("council", false, "")
	_ = rootCmd.Flags().MarkDeprecated("showcase", "it had no effect")
	_ = rootCmd.Flags().MarkDeprecated("power", "it had no effect; use /power in a chat")
	_ = rootCmd.Flags().MarkDeprecated("council", "it had no effect; use /council in a chat")
	rootCmd.Flags().BoolVar(&teachMode, "teach", false, "explain reasoning as the agent works")
	rootCmd.Flags().IntVar(&teachDepth, "teach-depth", 2, "explanation depth: 1=what, 2=why, 3=how")
	rootCmd.Flags().BoolVar(&autoSkillFlag, "auto-skill", false, "auto-detect project and install matching skills")
	rootCmd.Flags().BoolVarP(&versionFlag, "version", "v", false, "output the version number")
	rootCmd.Flags().BoolVar(&refreshCatalogFlag, "refresh-catalog", false, "refresh the relay model catalog before starting")
	rootCmd.Flags().BoolVar(&skipCatalogRefreshFlag, "no-auto-catalog-refresh", false, "disable automatic catalog refresh when cache is missing, empty, or stale")
	rootCmd.Flags().BoolVar(&recoverFlag, "recover", false, "scan for interrupted sessions and offer to resume")
	rootCmd.Flags().BoolVar(&startupProfileFlag, "startup-profile", false, "print startup performance profile")
	rootCmd.PersistentFlags().BoolVarP(&quietFlag, "quiet", "q", false, "suppress non-essential output (spinners, progress, decoration); machine-parseable output only")
	rootCmd.PersistentFlags().BoolVar(&envKeysFlag, "env-keys", false, "use provider keys from the environment, such as OPENAI_API_KEY, before the keychain (same as REFLECT_ENV_KEYS=1)")
	rootCmd.PersistentFlags().StringVar(&cwdFlag, "cwd", "", "run against this project directory instead of the current one")
	preflightCmd.Flags().BoolVar(&preflightLiveFlag, "live", false, "verify selected provider connectivity and authentication")
	preflightCmd.Flags().BoolVar(&preflightJSON, "json", false, "output preflight report as JSON")
	doctorCmd.Flags().BoolVar(&doctorJSONFlag, "json", false, "output diagnostics as JSON")
	rootCmd.AddCommand(versionCmd)
	rootCmd.AddCommand(setupCmd)
	rootCmd.AddCommand(initCmd)
	rootCmd.AddCommand(doctorCmd)
	rootCmd.AddCommand(preflightCmd)
	rootCmd.AddCommand(credentialsCmd)
	rootCmd.AddCommand(configCmd)
	rootCmd.AddCommand(mcpCmd)
	rootCmd.AddCommand(sessionsCmd)
	rootCmd.AddCommand(toolsCmd)
	rootCmd.AddCommand(pluginCmd)
	rootCmd.AddCommand(completionCmd)
	rootCmd.AddCommand(researchCmd)
	rootCmd.AddCommand(contextCmd)
	rootCmd.AddCommand(fingerprintCmd)
	rootCmd.AddCommand(cmdHistoryCmd)
	rootCmd.AddCommand(planCmd)
	rootCmd.AddCommand(rulesCmd)
	rootCmd.AddCommand(costCmd)
	rootCmd.AddCommand(featuresCmd)
	rootCmd.AddCommand(execCmd)
	rootCmd.AddCommand(daemonCmd)
	rootCmd.AddCommand(webCmd)
	rootCmd.AddCommand(agentCmd)
	rootCmd.AddCommand(missionCmd)
	rootCmd.AddCommand(searchCmd)
	rootCmd.AddCommand(specCmd)
	rootCmd.AddCommand(snapshotCmd)
	rootCmd.AddCommand(evalCmd)
	rootCmd.AddCommand(harnessCmd)
	rootCmd.AddCommand(recoverCmd)
	rootCmd.AddCommand(manpageCmd)
	rootCmd.AddCommand(updateCmd)
	rootCmd.AddCommand(bugReportCmd)
	completionCmd.AddCommand(completionInstallCmd)
}

// Command group IDs used to organize the root help output. Grouping is
// presentation-only: command names, flags, and behavior are unchanged.
const (
	groupCore      = "core"
	groupWorkflow  = "workflow"
	groupContext   = "context"
	groupConfigure = "configure"
	groupDiagnose  = "diagnose"
	groupReference = "reference"
)

// groupRootCommands assigns every root command to a help group and registers
// the groups in display order. It is idempotent so it can run from both the
// production entrypoint and tests. Unknown commands fall into "reference" so a
// newly added command is never hidden from help.
var groupRegistration sync.Once

func groupRootCommands() {
	groupRegistration.Do(func() {
		rootCmd.AddGroup(
			&cobra.Group{ID: groupCore, Title: "Core:"},
			&cobra.Group{ID: groupWorkflow, Title: "Workflow:"},
			&cobra.Group{ID: groupContext, Title: "Context & memory:"},
			&cobra.Group{ID: groupConfigure, Title: "Configure:"},
			&cobra.Group{ID: groupDiagnose, Title: "Diagnose:"},
			&cobra.Group{ID: groupReference, Title: "Reference:"},
		)
	})

	groups := map[string]string{
		// Core: the primary product surfaces.
		"exec":    groupCore,
		"daemon":  groupCore,
		"web":     groupCore,
		"agent":   groupCore,
		"mission": groupCore,
		"acp":     groupCore,
		"bg":      groupCore,
		"attach":  groupCore,
		"setup":   groupCore,
		"init":    groupCore,

		// Workflow: review, plan, verify, and task orchestration.
		"plan":       groupWorkflow,
		"workspace":  groupWorkflow,
		"review":     groupWorkflow,
		"verify":     groupWorkflow,
		"harness":    groupWorkflow,
		"eval":       groupWorkflow,
		"issue":      groupWorkflow,
		"work":       groupWorkflow,
		"pr":         groupWorkflow,
		"spec":       groupWorkflow,
		"checkpoint": groupWorkflow,
		"resume":     groupWorkflow,
		"recover":    groupWorkflow,

		// Context & memory: codebase context and learned state.
		"context":     groupContext,
		"fingerprint": groupContext,
		"search":      groupContext,
		"learn":       groupContext,
		"taste":       groupContext,
		"sessions":    groupContext,
		"snapshot":    groupContext,
		"share":       groupContext,

		// Configure: settings, credentials, integrations.
		"config":      groupConfigure,
		"credentials": groupConfigure,
		"models":      groupConfigure,
		"mcp":         groupConfigure,
		"plugin":      groupConfigure,
		"skills":      groupConfigure,
		"toolset":     groupConfigure,
		"tools":       groupConfigure,
		"permissions": groupConfigure,
		"rules":       groupConfigure,
		"trust":       groupConfigure,
		"features":    groupConfigure,
		"cloud":       groupConfigure,
		"governance":  groupConfigure,

		// Diagnose: health, readiness, cost, and safety.
		"doctor":      groupDiagnose,
		"preflight":   groupDiagnose,
		"path":        groupDiagnose,
		"status":      groupDiagnose,
		"cost":        groupDiagnose,
		"usage":       groupDiagnose,
		"stats":       groupDiagnose,
		"audit":       groupDiagnose,
		"securitylog": groupDiagnose,
		"ecosystem":   groupDiagnose,
		"bug-report":  groupDiagnose,

		// Reference: lookup and misc utilities.
		"version":    groupReference,
		"completion": groupReference,
		"manpage":    groupReference,
		"update":     groupReference,
		"feedback":   groupReference,
		"changes":    groupReference,
		"graph":      groupReference,
		"history":    groupReference,
		"research":   groupReference,
	}

	for _, cmd := range rootCmd.Commands() {
		if cmd.GroupID != "" {
			continue
		}
		// Cobra's built-in help command is intentionally left ungrouped so it
		// stays under "Additional Commands".
		if cmd.Name() == "help" {
			continue
		}
		if g, ok := groups[cmd.Name()]; ok {
			cmd.GroupID = g
		} else {
			cmd.GroupID = groupReference
		}
	}
}

// confirmDangerousSkipPermissions enforces a safety guard when
// --dangerously-skip-permissions is set. It skips normal permission prompts,
// but does not disable hooks, spec gates, or dry-run.
// In a terminal, it requires typing the full confirmation token (not a single
// key) so a stray keystroke or terminal-escape trickery cannot confirm it. In
// non-interactive mode (CI, scripts), it requires the
// REFLECT_DANGEROUSLY_SKIP_PERMISSIONS=1 environment variable.
func confirmDangerousSkipPermissions() error {
	if isStdinTerminal() {
		fmt.Fprintf(os.Stderr, "Type %s to confirm skipping permission prompts: ", dangerSkipConfirmToken)
		scanner := bufio.NewScanner(os.Stdin)
		if !scanner.Scan() {
			return fmt.Errorf("--dangerously-skip-permissions requires confirmation")
		}
		answer := strings.TrimSpace(strings.ToLower(scanner.Text()))
		if !strings.EqualFold(answer, dangerSkipConfirmToken) {
			return fmt.Errorf("--dangerously-skip-permissions declined; aborting")
		}
		return nil
	}
	// Non-interactive: require explicit env var override.
	if os.Getenv("REFLECT_DANGEROUSLY_SKIP_PERMISSIONS") != "1" {
		return fmt.Errorf("--dangerously-skip-permissions requires REFLECT_DANGEROUSLY_SKIP_PERMISSIONS=1 in non-interactive mode")
	}
	return nil
}

// dangerSkipConfirmToken is the exact string a user must type to confirm
// --dangerously-skip-permissions. It is deliberately longer and distinct from
// the flag name so it cannot be triggered by a stray keystroke, shell
// autocomplete, or a single injected line — the user must understand and
// intentionally type the confirmation.
const dangerSkipConfirmToken = "i-understand-the-risks-skip-permissions"

// isStdinTerminal reports whether stdin is connected to a terminal.
// Delegates to the shared stdinIsTerminal so tests can override uniformly.
func isStdinTerminal() bool {
	return stdinIsTerminal()
}

var completionCmd = &cobra.Command{
	Use:   "completion [bash|zsh|fish|powershell|json]",
	Short: "Generate shell completion script",
	Long: `To load completions:

Bash:
  source <(reflect completion bash)
  # To load completions for each session, execute once:
  # Linux:
  reflect completion bash > /etc/bash_completion.d/reflect
  # macOS:
  reflect completion bash > /usr/local/etc/bash_completion.d/reflect

Zsh:
  source <(reflect completion zsh)
  # To load completions for each session, execute once:
  reflect completion zsh > "${fpath[1]}/_reflect"

Fish:
  reflect completion fish | source
  # To load completions for each session, execute once:
  reflect completion fish > ~/.config/fish/completions/reflect.fish

PowerShell:
  reflect completion powershell | Out-String | Invoke-Expression
  # To load completions for every new session, run:
  reflect completion powershell > reflect.ps1
  # and source this file from your PowerShell profile.

JSON:
  reflect completion json
  # Print a machine-readable command/flag spec for IDE integration.
`,
	DisableFlagsInUseLine: true,
	ValidArgs:             []string{"bash", "zsh", "fish", "powershell", "json"},
	Args:                  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		switch args[0] {
		case "bash":
			_ = cmd.Root().GenBashCompletion(cmd.OutOrStdout())
		case "zsh":
			_ = cmd.Root().GenZshCompletion(cmd.OutOrStdout())
		case "fish":
			_ = cmd.Root().GenFishCompletion(cmd.OutOrStdout(), true)
		case "powershell":
			_ = cmd.Root().GenPowerShellCompletionWithDesc(cmd.OutOrStdout())
		case "json":
			jsonStr, err := NewCompletionGenerator().GenerateJSON()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				return
			}
			_, _ = cmd.OutOrStdout().Write([]byte(jsonStr))
			_, _ = cmd.OutOrStdout().Write([]byte("\n"))
		}
	},
}

var completionInstallCmd = &cobra.Command{
	Use:   "install [bash|zsh|fish]",
	Short: "Install shell completion script to the default location",
	Long: `Install the shell completion script to the standard location for your OS.

Bash:
  reflect completion install bash
  # Installs to ~/.local/share/bash-completion/completions/reflect (Linux)
  # or /opt/homebrew/etc/bash_completion.d/reflect (macOS Homebrew)

Zsh:
  reflect completion install zsh
  # Installs to the first directory in $fpath (e.g. /usr/local/share/zsh/site-functions/_reflect)

Fish:
  reflect completion install fish
  # Installs to ~/.config/fish/completions/reflect.fish`,
	DisableFlagsInUseLine: true,
	ValidArgs:             []string{"bash", "zsh", "fish"},
	Args:                  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		shell := args[0]
		path, err := InstallCompletion(shell)
		if err != nil {
			return err
		}

		// Generate the completion script.
		var script strings.Builder
		switch shell {
		case "bash":
			_ = cmd.Root().GenBashCompletion(&script)
		case "zsh":
			_ = cmd.Root().GenZshCompletion(&script)
		case "fish":
			_ = cmd.Root().GenFishCompletion(&script, true)
		}

		// Ensure parent directory exists.
		dir := path[:strings.LastIndex(path, "/")]
		if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- shell completion directory must be traversable
			return fmt.Errorf("cannot create directory %s: %w", dir, err)
		}

		if err := os.WriteFile(path, []byte(script.String()), 0o644); err != nil { // #nosec G306 -- completion scripts are intentionally user-readable
			return fmt.Errorf("cannot write completion script: %w", err)
		}

		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s completion to %s\n",
			auditTint("Installed", doneGreen), shell, auditTint(path, textPrimary)); err != nil {
			return fmt.Errorf("cannot write completion message: %w", err)
		}
		return nil
	},
}

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Check for reflect updates",
	Long:  "Check GitHub for a newer reflect release and print upgrade instructions.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Same resolution as `reflect --version`, so `go install ...@vX.Y.Z` and
		// source builds compare their real version instead of "dev".
		ver := DisplayVersion()
		prog := NewCLIProgress("Update check", []string{"Checking GitHub for updates"})
		defer prog.Abort()
		prog.StartStep(0)
		release, err := update.Check(ver)
		prog.CompleteStep(0)
		prog.Done()
		if err != nil {
			cmd.Println(auditTint("Update check failed: "+err.Error(), errorCoral))
			return nil
		}
		if release == nil {
			cmd.Println(auditTint("reflect is up to date ("+ver+")", doneGreen))
			return nil
		}
		cmd.Println(auditTint("Update available: ", warnAmber) + auditTint(ver+" -> "+release.TagName, textPrimary))
		cmd.Println(auditTint(release.URL, textMuted))
		cmd.Println()
		cmd.Println(auditTint("Release notes:", textPrimary))
		cmd.Println(release.Body)
		return nil
	},
}

var bugReportCmd = &cobra.Command{
	Use:   "bug-report",
	Short: "Print a redacted diagnostic report for bug reports",
	Long: `Print a redacted environment report suitable for pasting into a GitHub issue.

Includes: version, platform, Go version, provider status, and doctor output.
API keys and secrets are never included.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		var b strings.Builder
		b.WriteString("## reflect bug report\n\n")
		b.WriteString(fmt.Sprintf("- **Version:** %s\n", versionLine()))
		b.WriteString(fmt.Sprintf("- **Platform:** %s\n", update.Platform()))
		b.WriteString(fmt.Sprintf("- **Go:** %s\n", runtime.Version()))
		b.WriteString(fmt.Sprintf("- **OS/Arch:** %s/%s\n", runtime.GOOS, runtime.GOARCH))
		b.WriteString("\n## Doctor output\n\n```\n")
		settings := reflectconfig.LoadSettings()
		b.WriteString(doctorReport(settings))
		b.WriteString("\n```\n")
		cmd.Print(b.String())
		return nil
	},
}

// versionInfo is the machine-readable version output.
type versionInfo struct {
	Version   string `json:"version"`
	BuildDate string `json:"build_date,omitempty"`
}

var versionJSON bool

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print reflect version",
	Run: func(cmd *cobra.Command, args []string) {
		if versionJSON {
			info := versionInfo{Version: DisplayVersion()}
			if d := strings.TrimSpace(buildDate); d != "" && d != "unknown" {
				info.BuildDate = d
			}
			out, err := json.MarshalIndent(info, "", "  ")
			if err != nil {
				if _, ferr := fmt.Fprintf(cmd.ErrOrStderr(), "marshaling version: %v\n", err); ferr != nil {
					// Best effort, ignore error
				}
				return
			}
			cmd.Println(string(out))
			return
		}
		cmd.Println(versionLine())
	},
}

func init() {
	versionCmd.Flags().BoolVar(&versionJSON, "json", false, "output version as JSON")
}

var setupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Run first-time setup again",
	RunE: func(cmd *cobra.Command, args []string) error {
		onboarding.Welcome(version)
		return onboarding.RunSetup()
	},
}

var initCmd = &cobra.Command{
	Use:   "init",
	Short: "Interactive onboarding wizard for first-time setup",
	Long:  "Launch the interactive setup wizard to configure credentials, select providers/models, and initialize reflect.",
	RunE: func(cmd *cobra.Command, args []string) error {
		onboarding.Welcome(version)
		return onboarding.RunSetup()
	},
}

var doctorJSONFlag bool

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Run local diagnostics",
	RunE: func(cmd *cobra.Command, args []string) error {
		settings, err := loadEffectiveSettings()
		if err != nil {
			return err
		}
		if doctorJSONFlag {
			cmd.Println(doctorJSON(settings))
		} else {
			prog := NewCLIProgress("Doctor", []string{"Running diagnostics"})
			defer prog.Abort()
			prog.StartStep(0)
			report := doctorReport(settings)
			prog.CompleteStep(0)
			prog.Done()
			cmd.Println(report)
		}
		return nil
	},
}

var preflightJSON bool

var preflightCmd = &cobra.Command{
	Use:   "preflight",
	Short: "Check local readiness; use --live to verify the selected provider",
	RunE: func(cmd *cobra.Command, args []string) error {
		settings, err := loadEffectiveSettings()
		if err != nil {
			return err
		}
		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}
		if preflightLiveFlag {
			limit := timeout
			if limit <= 0 {
				limit = 15 * time.Second
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, limit)
			defer cancel()
		}
		// Only the live provider verification is slow enough to animate, and
		// only when the output is a human report (JSON must stay pure).
		animate := preflightLiveFlag && !preflightJSON
		var prog *CLIProgress
		if animate {
			prog = NewCLIProgress("Preflight", []string{"Verifying provider"})
			defer prog.Abort()
			prog.StartStep(0)
		}
		r := reflectconfig.EnginePreflightReportWithSettings(ctx, settings, reflectconfig.EnginePreflightOptions{VerifyLive: preflightLiveFlag})
		if prog != nil {
			prog.CompleteStep(0)
			prog.Done()
		}
		if preflightJSON {
			out, err := json.MarshalIndent(r, "", "  ")
			if err != nil {
				return fmt.Errorf("marshaling preflight: %w", err)
			}
			cmd.Println(string(out))
		} else {
			out := reflectconfig.FormatEnginePreflight(r)
			cmd.Println(out)
		}
		if !r.Ready {
			for _, check := range r.Checks {
				if check.Name == "model_tools" && string(check.Status) == "fail" {
					if strings.Contains(check.Detail, "custom gateway") {
						return fmt.Errorf("%s", check.Detail)
					}
					if strings.Contains(check.Detail, "unknown") {
						return fmt.Errorf("model tool support is unknown — run reflect models refresh or choose a verified model in /config")
					}
					return fmt.Errorf("selected model does not support coding tools — choose another model in /config")
				}
			}
			if preflightLiveFlag {
				return fmt.Errorf("live preflight failed — review the checks above")
			}
			return fmt.Errorf("preflight failed — review the checks above and use /config to fix the selection")
		}
		return nil
	},
}

// printConfigSetResult renders the result of a successful config write,
// showing a modern old → new transition when the value actually changed.
// Settable keys are non-secret (API keys error out before reaching here),
// so displaying the prior value cannot leak a secret.
func printConfigSetResult(cmd *cobra.Command, key, newVal string, settings reflectconfig.Settings) {
	oldVal, hadOld := reflectconfig.SettingValue(settings, key)
	if hadOld && oldVal != "" && oldVal != newVal {
		cmd.Println(auditTint(key, textPrimary) + auditTint(": ", textMuted) + auditTint(oldVal, textMuted) + auditTint(" → ", reflectColor) + auditTint(newVal, textPrimary) + auditTint(" (updated)", doneGreen))
		return
	}
	cmd.Println(auditTint("updated ", doneGreen) + auditTint(key, textPrimary))
}

var configCmd = &cobra.Command{
	Use:   "config [get|set|provider|model|keys|routing-preview|migrate-deployments]",
	Short: "Show or update settings",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			switch args[0] {
			case "get":
				if len(args) != 2 {
					return fmt.Errorf("usage: reflect config get <key>")
				}
				settings, err := loadEffectiveSettings()
				if err != nil {
					return err
				}
				value, ok := reflectconfig.SettingValue(settings, args[1])
				if !ok {
					return fmt.Errorf("unsupported setting key %q", args[1])
				}
				if value == "" {
					cmd.Println(auditTint("(unset)", textMuted))
				} else {
					cmd.Println(value)
				}
				return nil
			case "set":
				if len(args) < 3 {
					return fmt.Errorf("usage: reflect config set <key> <value>")
				}
				key := args[1]
				newVal := strings.Join(args[2:], " ")
				settings, err := loadEffectiveSettings()
				if err != nil {
					return err
				}
				if err := reflectconfig.SetGlobalSetting(key, newVal); err != nil {
					return err
				}
				printConfigSetResult(cmd, key, newVal, settings)
				return nil
			case "provider":
				if len(args) < 2 {
					return fmt.Errorf("usage: reflect config provider <name>")
				}
				newVal := strings.Join(args[1:], " ")
				settings, err := loadEffectiveSettings()
				if err != nil {
					return err
				}
				if err := reflectconfig.SetGlobalSetting("provider", newVal); err != nil {
					return err
				}
				printConfigSetResult(cmd, "provider", newVal, settings)
				return nil
			case "model":
				if len(args) < 2 {
					return fmt.Errorf("usage: reflect config model <name>")
				}
				newVal := strings.Join(args[1:], " ")
				settings, err := loadEffectiveSettings()
				if err != nil {
					return err
				}
				if err := reflectconfig.SetGlobalSetting("model", newVal); err != nil {
					return err
				}
				printConfigSetResult(cmd, "model", newVal, settings)
				return nil
			case "keys":
				cmd.Println(apiKeyConfigSummary())
				return nil
			case "routing-preview":
				if len(args) < 2 {
					return fmt.Errorf("usage: reflect config routing-preview <model>")
				}
				settings, err := loadEffectiveSettings()
				if err != nil {
					return err
				}
				out, err := reflectconfig.RoutingPreviewJSONWithSettings(cmd.Context(), settings, strings.Join(args[1:], " "))
				if err != nil {
					return err
				}
				cmd.Println(out)
				return nil
			default:
				return fmt.Errorf("unknown config action %q", args[0])
			}
		}
		settings, err := loadEffectiveSettings()
		if err != nil {
			return err
		}
		cmd.Println(settingsSummary(settings))
		return nil
	},
}

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Show MCP configuration; run or register reflect as an MCP server",
	Long: "With no subcommand, summarizes the MCP servers reflect connects to (consumes).\n" +
		"  reflect mcp serve   — run reflect itself as an MCP server over stdio\n" +
		"  reflect mcp config  — print the JSON block to register reflect in Claude Desktop/Cursor/Windsurf",
	RunE: func(cmd *cobra.Command, args []string) error {
		settings, err := loadEffectiveSettings()
		if err != nil {
			return err
		}
		cmd.Println(mcpConfigSummary(settings))
		return nil
	},
}

var sessionsCmd = &cobra.Command{
	Use:   "sessions",
	Short: "List saved sessions",
	Run: func(cmd *cobra.Command, args []string) {
		cmd.Println(sessionsSummary())
	},
}

var toolsJSON bool

var toolsCmd = &cobra.Command{
	Use:   "tools",
	Short: "List tools supplied by the selected harness",
	RunE: func(cmd *cobra.Command, _ []string) error {
		plan, err := activeHarnessPlan()
		if err != nil {
			return err
		}
		eager, lazy := selectedNativeTools(plan)
		if name := plan.Choice("tools"); name != "tools.standard" {
			eager, err = replacementTools(cmd.Context(), plan, "")
			if err != nil {
				return err
			}
		}
		if toolsJSON {
			tools := append(eager, lazy...)
			type toolEntry struct {
				Name        string   `json:"name"`
				Description string   `json:"description"`
				Risk        string   `json:"risk"`
				ReadOnly    bool     `json:"read_only"`
				Categories  []string `json:"categories,omitempty"`
				Aliases     []string `json:"aliases,omitempty"`
			}
			entries := make([]toolEntry, len(tools))
			for i, t := range tools {
				risk := "medium"
				if rp, ok := t.(tool.RiskLevelProvider); ok && rp.RiskLevel() != "" {
					risk = rp.RiskLevel()
				}
				var aliases []string
				if aliased, ok := t.(tool.AliasedTool); ok {
					aliases = aliased.Aliases()
				}
				entries[i] = toolEntry{
					Name: t.Name(), Description: t.Description(), Risk: risk,
					ReadOnly: tool.IsReadOnly(t.Name()), Categories: tool.IntentCategoriesForTool(t.Name()), Aliases: aliases,
				}
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(entries)
		}
		if plan.Choice("tools") != "tools.standard" {
			cmd.Println(formatReplacementTools(eager))
			return nil
		}
		cmd.Println(formatBuiltInTools(eager, lazy))
		return nil
	},
}

func init() {
	toolsCmd.Flags().BoolVar(&toolsJSON, "json", false, "output tools as JSON")
}

var pluginCmd = &cobra.Command{
	Use:   "plugin",
	Short: "Manage plugins",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.Println(plugin.Summary())
		return nil
	},
}

var (
	researchGrep      string
	researchDirection string
	researchBudgetMin int
	researchBranch    string
	researchResults   string
)

var researchCmd = &cobra.Command{
	Use:   "research [flags] <metric-command>",
	Short: "Autonomous research loop (Karpathy autoresearch pattern)",
	Long:  "reflect research --grep '^val_bpb:' --direction lower 'uv run train.py'",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return fmt.Errorf("metric command is required")
		}
		cfg := ResearchConfig{
			MetricCmd:    strings.Join(args, " "),
			MetricGrep:   researchGrep,
			Direction:    researchDirection,
			Budget:       researchBudgetMin,
			BranchPrefix: researchBranch,
			ResultsFile:  researchResults,
		}
		return runPrint(BuildResearchPrompt(cfg))
	},
}

func init() {
	researchCmd.Flags().StringVar(&researchGrep, "grep", "", "grep pattern to extract metric from run.log")
	researchCmd.Flags().StringVar(&researchDirection, "direction", "lower", "optimization direction: lower or higher")
	researchCmd.Flags().IntVar(&researchBudgetMin, "budget", 5, "time budget per experiment in minutes")
	researchCmd.Flags().StringVar(&researchBranch, "branch", "autoresearch", "git branch prefix")
	researchCmd.Flags().StringVar(&researchResults, "results", "results.tsv", "results TSV file path")
}

var (
	contextFocus  string
	contextOutput string
)

var contextCmd = &cobra.Command{
	Use:   "context",
	Short: "Export project context as a single document for use in any LLM",
	RunE: func(cmd *cobra.Command, args []string) error {
		if contextOutput != "" {
			var prog *CLIProgress
			if !IsQuiet() {
				prog = NewCLIProgress("Context", []string{"Building project context"})
				defer prog.Abort()
				prog.StartStep(0)
			}
			if err := ExportContextToFile("", contextFocus, contextOutput); err != nil {
				if prog != nil {
					prog.FailStep(0, err.Error())
				}
				return err
			}
			if prog != nil {
				prog.CompleteStep(0)
				prog.Done()
			}
			cmd.Println(auditTint("Context exported to", doneGreen) + " " + auditTint(contextOutput, textPrimary))
			return nil
		}
		result, err := ExportContext("", contextFocus)
		if err != nil {
			return err
		}
		cmd.Print(result)
		return nil
	},
}

func init() {
	contextCmd.Flags().StringVar(&contextFocus, "focus", "", "focus on a specific area (e.g., 'engine', 'auth')")
	contextCmd.Flags().StringVarP(&contextOutput, "output", "o", "", "write context to a file instead of stdout")
}

// Execute runs the root command.
// applyCwdFlag changes the process working directory when --cwd is set, so
// every downstream path (session store, tools, repo map, git) resolves against
// the requested project. It is a no-op when the flag is empty.
func applyCwdFlag() error {
	dir := strings.TrimSpace(cwdFlag)
	if dir == "" {
		return nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("--cwd %q: %w", dir, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("--cwd %q: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("--cwd %q is not a directory", dir)
	}
	if err := os.Chdir(abs); err != nil {
		return fmt.Errorf("--cwd %q: %w", dir, err)
	}
	return nil
}

func executeRoot() error {
	if err := validateChatCommandComposition(); err != nil {
		return fmt.Errorf("invalid slash-command composition: %w", err)
	}
	// Cobra defaults command output to stderr when no writer is configured.
	// The process entrypoint must make stdout/stderr semantics explicit so
	// scripts can safely pipe data and diagnostics never corrupt structured
	// output.
	rootCmd.SetOut(os.Stdout)
	rootCmd.SetErr(os.Stderr)
	// Assign help groups after every package init() has registered its
	// command, so the grouping sees the complete command tree.
	groupRootCommands()
	markUsageErrors()
	defer mountedHarness.Store(nil)
	// They run in process groups of their own, so nothing else ends them.
	defer func() { _ = tool.CloseAllMCPServers() }()
	return rootCmd.Execute()
}

var recoverCmd = &cobra.Command{
	Use:   "recover [session-id]",
	Short: "Scan for interrupted sessions and resume",
	Long: `Scan for sessions that were interrupted (crash, terminal close, etc.)
and offer to resume them. If a session-id is provided, resume that specific session.

Examples:
  reflect recover              # List interrupted sessions
  reflect recover abc123       # Resume specific session
  reflect --recover            # Auto-resume most recent interrupted session`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			s, note, err := session.ResumeSession(args[0])
			if err != nil {
				return err
			}
			cmd.Println(note)
			cmd.Println(auditTint("Resuming session ", textPrimary) + auditTint(s.ID, toolGold) + auditTint(fmt.Sprintf(" (%d messages, %s/%s)", len(s.Messages), s.Provider, s.Model), textMuted))
			return resumeRecoveredSession(context.Background(), s.ID)
		}

		// Scan and list
		candidates := session.ScanForRecovery()
		cmd.Println(session.FormatRecoveryCandidates(candidates))

		if len(candidates) > 0 {
			cmd.Println(auditTint("Resume with: reflect recover <id>", textMuted))
			cmd.Println(auditTint("Or launch TUI with: reflect --recover", textMuted))
		}
		return nil
	},
}

func resumeRecoveredSession(ctx context.Context, sessionID string) error {
	resumeID = sessionID
	continueFlag = false
	if err := recoverEnsureCatalogBeforeAgent(ctx, false); err != nil {
		return err
	}
	return recoverRunChat()
}
