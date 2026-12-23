package cmd

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/reflecterr"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"

	"github.com/spf13/cobra"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/streaming"
	"github.com/GrayCodeAI/reflect/internal/multiagent/agents"
	"github.com/GrayCodeAI/reflect/internal/notify"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	cloud "github.com/GrayCodeAI/reflect/internal/platform/cloud"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/session"
)

var (
	execOutputFormat string
	execAutoLevel    autonomyFlag
	execModel        string
	execMaxTurns     int
	execAgent        string
	execSessionID    string
	execWorktree     bool
	execWorktreeName string
	execFanout       int
	execFanoutVerify string
	execFanoutApply  string
	execEphemeral    bool
	execJSON         bool
	execSteerFile    string
	execRecipePath   string
	execSpace        string
)

// ExitCodeError wraps a non-zero exit code so it can be returned from RunE
// instead of calling os.Exit directly. This allows deferred cleanup (worktree
// removal, global state restoration) to run before the process exits.
type ExitCodeError struct {
	Code int
	Err  error
	Hint string // what the user can do about it, if that's known

	signal os.Signal // what ended the command, if a signal did
}

// Exit ends Reflect the way the command ended.
func (e *ExitCodeError) Exit() {
	if e.signal != nil {
		endBy(e.signal)
	}
	os.Exit(e.Code)
}

func (e *ExitCodeError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("exit code %d", e.Code)
}

func (e *ExitCodeError) Unwrap() error { return e.Err }

// usageError marks a mistake in the command line.
func usageError(err error) error {
	if err == nil {
		return nil
	}
	return &ExitCodeError{Code: reflecterr.ExitUsage, Err: err}
}

// markUsageErrors does that for the flags and arguments of every command.
var markUsageErrors = sync.OnceFunc(func() {
	rootCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError(err) })
	var mark func(*cobra.Command)
	mark = func(c *cobra.Command) {
		if check := c.Args; check != nil {
			c.Args = func(c *cobra.Command, args []string) error { return usageError(check(c, args)) }
		}
		for _, sub := range c.Commands() {
			mark(sub)
		}
	}
	mark(rootCmd)
})

// runFailed is the failure of a run without the interface. Scripts go by its
// exit code, so that has to tell a wrong key from a busy provider.
func runFailed(what, reason string) *ExitCodeError {
	class := reflecterr.ClassifyError(errors.New(reason))
	return &ExitCodeError{Code: class.ExitCode, Err: errors.New(what + reason), Hint: class.Hint}
}

// ExecResult is the structured output for --output-format json.
type ExecResult struct {
	SessionID string `json:"session_id"`
	Response  string `json:"response"`
	ExitCode  int    `json:"exit_code"`
	TokensIn  int    `json:"tokens_in,omitempty"`
	TokensOut int    `json:"tokens_out,omitempty"`
	// CostUSD is what the session has cost so far. It is null if a model has
	// no listed price.
	CostUSD    *float64 `json:"cost_usd"`
	TurnsTaken int      `json:"turns_taken"`
	Duration   string   `json:"duration"`
	Model      string   `json:"model,omitempty"`
	Worktree   string   `json:"worktree,omitempty"`
	Branch     string   `json:"branch,omitempty"`
	// Error says why ExitCode isn't 0; StopReason is set when the run ended
	// before the task was finished (engine.StopReason).
	Error      string `json:"error,omitempty"`
	StopReason string `json:"stop_reason,omitempty"`
}

var execCmd = &cobra.Command{
	Use:   "exec [prompt]",
	Short: "Execute a single command non-interactively",
	Long: `Execute a prompt in non-interactive mode for scripting and CI/CD.

Supports piping from stdin, JSON output format, and autonomy levels.

Use --ephemeral to skip session persistence (ideal for CI runs).
Use --json for JSON output (alias for --output-format json).
Use --output-format stream-json for newline-delimited progress events.
Use --output ndjson for the typed NDJSON contract (one JSON event per line:
session_start, message_delta/final, tool_start/end, usage, error, done).
Use --steer-file to feed guidance into the live run between tool batches.
Use --recipe file.yaml to run a versioned recipe (instructions, mcp_servers, skills, params).

Nobody can approve a tool call in such a run. A call that needs approval is
refused, and the model is told so. Autonomy levels (--auto):
  semi-auto (default)  Run reads, edits in the workspace, and commands that are
                       harmless or usual for a build, such as go test
  yolo                 Run everything. Destructive commands stay blocked
  manual               Run nothing that a permission rule doesn't allow
Permission rules in the settings allow or refuse single tools and commands.

Examples:
  reflect exec "analyze this codebase"
  reflect exec "fix the failing test"
  reflect exec --auto yolo "fix the tests and commit"
  reflect exec --timeout 10m "update the dependencies"
  reflect exec --json "what files are in src/"
  reflect exec --ephemeral --json "run tests and report" > result.json
  echo "explain main.go" | reflect exec -
  reflect exec --steer-file steer.txt "refactor the parser"
  reflect exec --agent reviewer "review the latest commit"
  reflect exec --model claude-sonnet-4-6 "quick fix: typo in README"`,
	Args: cobra.MaximumNArgs(1),
	RunE: runExec,
}

func init() {
	execCmd.Flags().StringVarP(&execOutputFormat, "output-format", "o", "text", "Output format: text, json, stream-json, or ndjson")
	execCmd.Flags().StringVar(&execOutputFormat, "output", "text", "Alias for --output-format (e.g. --output ndjson)")
	execCmd.Flags().Var(&execAutoLevel, "auto", autonomyFlagUsage)
	execCmd.Flags().StringVarP(&execModel, "model", "m", "", "Model ID to use")
	execCmd.Flags().StringVar(&provider, "provider", "", "Provider to use (openai, ollama, ...), if not the one that has the model")
	execCmd.Flags().IntVar(&execMaxTurns, "max-turns", 0, "Maximum agentic turns (0 = unlimited)")
	execCmd.Flags().DurationVar(&timeout, "timeout", 0, "Time budget for the run, such as 10m (0 = unlimited)")
	execCmd.Flags().StringVar(&execAgent, "agent", "", "Agent persona to use (from Reflect user state)")
	execCmd.Flags().StringVarP(&execSessionID, "session-id", "s", "", "Continue an existing session")
	execCmd.Flags().StringVar(&resumeID, "resume", "", "Resume a session by ID (use --session-id to name a fork)")
	execCmd.Flags().BoolVar(&forkSessionFlag, "fork-session", false, "Fork the resumed conversation into an independent session")
	execCmd.Flags().BoolVar(&continueFlag, "continue", false, "Continue the latest session in this workspace")
	execCmd.Flags().String("tag", "", "")
	_ = execCmd.Flags().MarkDeprecated("tag", "it had no effect")
	execCmd.Flags().BoolVarP(&execWorktree, "worktree", "w", false, "Run in an isolated git worktree")
	execCmd.Flags().IntVar(&execFanout, "fanout", 0, "Best-of-N: run the same prompt N times (2-5) in parallel-kept worktrees and print a comparison report; pick the winner to merge")
	execCmd.Flags().StringVar(&execFanoutVerify, "fanout-verify-cmd", "", "With --fanout: run this command in each candidate worktree (via the Workspace seam) and record pass/fail as compare evidence")
	execCmd.Flags().StringVar(&execFanoutApply, "fanout-apply-branch", "", "Apply one human-picked fanout branch onto HEAD (fast-forward/cherry-pick only, never auto-merge) and exit")
	execCmd.Flags().StringVar(&execWorktreeName, "worktree-name", "", "Branch name for worktree (auto-generated if empty)")
	execCmd.Flags().BoolVar(&execEphemeral, "ephemeral", false, "Skip session persistence (CI mode)")
	execCmd.Flags().BoolVarP(&execJSON, "json", "j", false, "JSON output (alias for --output-format json)")
	execCmd.Flags().StringVar(&execSteerFile, "steer-file", "", "Feed steering guidance from a file ('-' for live stdin lines): each non-empty line splices into the run between tool batches")
	execCmd.Flags().StringVar(&execRecipePath, "recipe", "", "Run a versioned recipe YAML file (instructions, mcp_servers, skills, params)")
	execCmd.Flags().StringVar(&execSpace, "space", "", "Assign this session to a local Space group (e.g. --space work)")
}

func runExec(command *cobra.Command, args []string) error {
	start := time.Now()

	if execJSON {
		execOutputFormat = "json"
	}
	if err := cmp.Or(
		validateExecOutput(execOutputFormat, execFanout),
		validateExecRecipeCombo(execRecipePath, execFanout),
		validateExecSpace(execSpace, execFanout),
	); err != nil {
		return usageError(err)
	}
	var recipe *Recipe
	if execRecipePath != "" {
		loaded, loadErr := LoadRecipe(execRecipePath)
		if loadErr != nil {
			return loadErr
		}
		recipe = loaded
	}

	prompt, err := resolveExecPrompt(args)
	if err != nil {
		return err
	}

	// GitHub Actions integration: when running inside a runner, derive the
	// prompt and mode (interactive vs automation) from the triggering event.
	ghaCtx := detectGitHubActions(os.Getenv, os.ReadFile)
	if ghaCtx.Active {
		if ghaCtx.Prompt != "" {
			prompt = ghaCtx.Prompt
		}
		if ghaCtx.Mode == GHAModeInteractive {
			prompt = "Respond conversationally to the following GitHub comment that mentioned you:\n\n" + prompt
		}
	}

	if recipe != nil {
		prompt, err = recipePrompt(recipe, prompt, defaultSkillRunner)
		if err != nil {
			return err
		}
	}

	plan, err := activeHarnessPlan()
	if err != nil {
		return err
	}
	if (execFanout > 1 || execWorktree) && (plan.Choice("tools") == "tools.ssh" || execSessionID != "" || resumeID != "" || continueFlag || forkSessionFlag || sessionIDFlag != "") {
		return errors.New("local worktree isolation requires a fresh local session")
	}
	// Apply one human-picked fan-out branch (ff/cherry-pick only; conflicts
	// block with ErrHumanRequired). No agent run happens on this path.
	if execFanoutApply != "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		return applyFanoutBranchCmd(cwd, execFanoutApply)
	}

	// Best-of-N fan-out: run the same prompt in N isolated worktrees and
	// print a comparison report so the winner can be picked and merged.
	if execFanout > 1 {
		prompt, err = expandExecSkill(prompt)
		if err != nil {
			return err
		}
		return runExecFanout(prompt, execFanout, ghaCtx)
	}

	// Worktree isolation: create a temporary worktree and chdir into it
	var wtPath, wtBranch string
	if execWorktree {
		cwd, _ := os.Getwd()
		base := getCurrentBranch(cwd)
		branch := execWorktreeName
		if branch == "" {
			branch = fmt.Sprintf("reflect-exec/%d-%s", start.UnixMilli(), randomHex(4))
		}
		var wtErr error
		wtPath, wtErr = createExecWorktree(cwd, base, branch)
		if wtErr != nil {
			return fmt.Errorf("worktree: %w", wtErr)
		}
		wtBranch = branch
		defer cleanupExecWorktree(cwd, wtPath, branch)
		if chdirErr := os.Chdir(wtPath); chdirErr != nil {
			return fmt.Errorf("chdir worktree: %w", chdirErr)
		}
		defer func() { _ = os.Chdir(cwd) }()
	}

	ctx, endInterruptible := interruptible(command.Context())
	defer endInterruptible()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	workspace, err := headlessWorkspace(ctx, plan)
	if err != nil {
		return err
	}
	record, writer, err := openExecRecord(cwd, workspace)
	if err != nil {
		return err
	}
	defer writer.Release()
	applyExecSpace(record, execSpace)
	var settings reflectconfig.Settings
	if workspace.remote == nil {
		if record.CWD != "" && record.CWD != cwd {
			if err := os.Chdir(record.CWD); err != nil {
				return fmt.Errorf("saved working directory %q: %w", record.CWD, err)
			}
			defer func(original string) { _ = os.Chdir(original) }(cwd)
			cwd = record.CWD
		}
		settings = reflectconfig.LoadSettings()
	} else {
		settings = reflectconfig.LoadGlobalSettings()
	}
	applyRecipeToSettings(recipe, &settings)
	prompt, err = expandExecSkill(prompt)
	if err != nil {
		return err
	}

	if title, detail := engine.WithheldNote(cwd); title != "" && workspace.remote == nil {
		_, _ = fmt.Fprintf(os.Stderr, "%s. %s\n", title, detail)
	}

	systemPrompt, err := buildSystemPromptWithOptions(cwd, true, true)
	if err != nil {
		return err
	}
	// If --agent is specified, prepend the agent persona
	var agentModel string
	if execAgent != "" {
		agentDef, lookupErr := agents.Get(execAgent)
		if lookupErr != nil {
			return fmt.Errorf("agent %q: %w", execAgent, lookupErr)
		}
		systemPrompt = agentDef.Prompt + "\n\n" + systemPrompt
		agentModel = agentDef.Model
	}

	// Create tool registry
	registry, err := workspace.registry(plan, settings, cwd)
	if err != nil {
		return err
	}

	// Resolve effective model/provider without mutating globals.
	// Priority: agent model > --model > recipe model > settings > global > auto-detect.
	effectiveModel, effectiveProvider := effectiveModelAndProvider(settings, firstNonEmptyTrimmed(agentModel, execModel, recipeModel(recipe)))

	// Create engine session
	sess, cfgErr := newConfiguredSessionInWorkspace(cwd, settings, effectiveProvider, effectiveModel, systemPrompt, registry, logger.New(io.Discard, logger.Error), recipeMaxTurns(recipe, execMaxTurns))
	if cfgErr != nil {
		return cfgErr
	}
	effectiveModel = sess.Model()

	limitUnattended(sess, ghaCtx)

	if err := restoreExecRecord(sess, record); err != nil {
		return fmt.Errorf("resume session %s: %w", record.ID, err)
	}
	if !execEphemeral {
		sess.KeepWAL(record.ID)
	}
	// Add the user prompt
	sess.AddUser(prompt)

	// Optional mid-run steering: enqueue --steer-file guidance before the
	// run so it splices into the agent loop between tool batches.
	if execSteerFile != "" {
		if steerErr := pumpExecSteering(sess, execSteerFile); steerErr != nil {
			return fmt.Errorf("--steer-file: %w", steerErr)
		}
	}

	// Run the agent loop
	events, err := sess.Stream(ctx)
	if err != nil {
		return fmt.Errorf("stream: %w", err)
	}

	// Collect response
	var response strings.Builder
	var totalIn, totalOut, turns, cacheRead, cacheWrite int
	var execErr, stopReason string
	jsonEnc := json.NewEncoder(os.Stdout)

	// G38 NDJSON contract: typed events, one JSON object per line on stdout.
	var ndEmitter *ndjsonEmitter
	if execOutputFormat == "ndjson" {
		ndEmitter = newNDJSONEmitter(os.Stdout, record.ID, effectiveModel)
		ndEmitter.start()
	}

	var firstTokenMs int
	for ev := range events {
		if ndEmitter != nil {
			ndEmitter.emitStreamEvent(ev)
		}
		switch ev.Type {
		case "content":
			if firstTokenMs == 0 && ev.Content != "" {
				firstTokenMs = int(time.Since(start).Milliseconds())
			}
			response.WriteString(ev.Content)
			if execOutputFormat == "text" {
				fmt.Print(ev.Content)
			}
			if execOutputFormat == "stream-json" {
				_ = jsonEnc.Encode(map[string]interface{}{
					"type":    "content",
					"content": ev.Content,
				})
			}
		case "usage":
			if ev.Usage != nil {
				totalIn += ev.Usage.PromptTokens
				totalOut += ev.Usage.CompletionTokens
				cacheRead += ev.Usage.CacheReadTokens
				cacheWrite += ev.Usage.CacheWriteTokens
				turns++
			}
		case "error":
			execErr = ev.Content
			if execOutputFormat == "stream-json" {
				_ = jsonEnc.Encode(map[string]interface{}{
					"type":    "error",
					"content": ev.Content,
				})
			}
		case "tool_use":
			if firstTokenMs == 0 {
				firstTokenMs = int(time.Since(start).Milliseconds())
			}
			if execOutputFormat == "text" && !IsQuiet() {
				_, _ = fmt.Fprintf(os.Stderr, "\n%s\n", auditTint("["+ev.ToolName+"]", infoSky))
			}
			if execOutputFormat == "stream-json" {
				_ = jsonEnc.Encode(map[string]interface{}{
					"type": "tool_use",
					"tool": ev.ToolName,
				})
			}
		case "tool_result":
			if execOutputFormat == "text" && !IsQuiet() {
				content := ev.Content
				if utf8.RuneCountInString(content) > 500 {
					content = string([]rune(content)[:500]) + "..."
				}
				_, _ = fmt.Fprintf(os.Stderr, "%s %s\n", auditTint("["+ev.ToolName+"]", infoSky), content)
			}
			if execOutputFormat == "stream-json" {
				_ = jsonEnc.Encode(map[string]interface{}{
					"type":   "tool_result",
					"tool":   ev.ToolName,
					"result": ev.Content,
				})
			}
		case "done":
			// A run stopped by a limit is not a completed task, and scripts
			// only have the exit code to tell.
			if err := ev.Incomplete(); err != nil && execErr == "" {
				execErr, stopReason = err.Error(), string(ev.StopReason)
			}
			if execOutputFormat == "stream-json" {
				done := map[string]interface{}{"type": "done"}
				if ev.StopReason != "" {
					done["stop_reason"] = ev.StopReason
				}
				_ = jsonEnc.Encode(done)
			}
		}
	}

	var failed *ExitCodeError
	if execErr != "" {
		failed = runFailed("exec failed: ", execErr)
	}
	signalled := interruptedBy(ctx)
	if signalled != nil {
		failed, execErr = signalled, signalled.Error()
	}
	exitCode := 0
	if failed != nil {
		exitCode = failed.Code
	}
	sessionID := record.ID

	if ndEmitter != nil {
		ndEmitter.finish(ExecResult{
			SessionID:  sessionID,
			Response:   response.String(),
			ExitCode:   exitCode,
			TokensIn:   totalIn,
			TokensOut:  totalOut,
			CostUSD:    knownCost(sess),
			TurnsTaken: turns,
			Duration:   time.Since(start).Round(time.Millisecond).String(),
			Model:      effectiveModel,
			Worktree:   wtPath,
			Branch:     wtBranch,
			Error:      execErr,
			StopReason: stopReason,
		}, response.String())
	}

	// Optional GrayCode Cloud accounting is fail-open: it never changes the
	// result, and the deferred wait is bounded by cloudUsageWait so a slow or
	// unreachable endpoint cannot hold the process open for long.
	waitCloudUsage := startCloudUsage(os.Stderr, func(cfg cloud.DeviceConfig) cloud.UsageEvent {
		return cloud.UsageEvent{
			EventID:                  fmt.Sprintf("exec-%d-%s", start.UnixMilli(), randomHex(8)),
			DeviceID:                 cfg.DeviceID,
			ProjectID:                cfg.ProjectID,
			SessionID:                sessionID,
			Capability:               cloud.CapabilityReflect,
			Model:                    effectiveModel,
			InputTokens:              totalIn,
			OutputTokens:             totalOut,
			CachedInputTokens:        cacheRead,
			CacheCreationInputTokens: cacheWrite,
			TokensUsed:               totalIn + totalOut,
			TokensSaved:              cacheRead,
			DurationMS:               int(time.Since(start).Milliseconds()),
			TTFTms:                   firstTokenMs,
			Status:                   map[bool]string{true: "failed", false: "completed"}[exitCode != 0],
			OccurredAt:               time.Now().UTC().Format(time.RFC3339),
		}
	})
	defer waitCloudUsage()

	// Persist session for resume/search (skip in ephemeral/CI mode)
	if !execEphemeral {
		if err := persistExecSession(record, sess); err != nil {
			return fmt.Errorf("save exec session %s: %w", record.ID, err)
		}
	}

	if execOutputFormat == "text" {
		if !strings.HasSuffix(response.String(), "\n") {
			fmt.Println()
		}
		if !IsQuiet() {
			summary := fmt.Sprintf("reflect: %d tokens in / %d out · %d turn(s) · %s · %s",
				totalIn, totalOut, turns, time.Since(start).Round(time.Millisecond), effectiveModel)
			if cacheRead > 0 || cacheWrite > 0 {
				summary = fmt.Sprintf("reflect: %d tokens in / %d out (cache %d read · %d write) · %d turn(s) · %s · %s",
					totalIn, totalOut, cacheRead, cacheWrite, turns, time.Since(start).Round(time.Millisecond), effectiveModel)
			}
			fmt.Fprintf(os.Stderr, "%s\n", auditTint(summary, textMuted))
		}
		if signalled != nil && !execEphemeral {
			_, _ = fmt.Fprintf(os.Stderr, "The session is saved. Go on with: reflect exec --resume %s \"...\"\n", sessionID)
		}
	}

	if execOutputFormat == "json" || execOutputFormat == "stream-json" {
		result := ExecResult{
			SessionID:  sessionID,
			Response:   response.String(),
			ExitCode:   exitCode,
			TokensIn:   totalIn,
			TokensOut:  totalOut,
			CostUSD:    knownCost(sess),
			TurnsTaken: turns,
			Duration:   time.Since(start).Round(time.Millisecond).String(),
			Model:      effectiveModel,
			Worktree:   wtPath,
			Branch:     wtBranch,
			Error:      execErr,
			StopReason: stopReason,
		}
		if execOutputFormat == "stream-json" {
			_ = jsonEnc.Encode(map[string]interface{}{
				"type":   "result",
				"result": result,
			})
		}
		if execOutputFormat == "json" {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(result); err != nil {
				return err
			}
		}
	}

	if failed != nil {
		return failed
	}
	return nil
}

func resolveExecPrompt(args []string) (string, error) {
	if len(args) == 0 {
		return "", usageError(errors.New("prompt is required (provide as argument or pipe via stdin with '-')"))
	}
	if args[0] == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("reading stdin: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	return args[0], nil
}

// --- Mid-run steering -------------------------------------------------------

// steerMaxLineBytes bounds a single steering line fed via --steer-file.
const steerMaxLineBytes = 1 << 20

// pumpExecSteering enqueues steering guidance from a file (or "-" for live
// stdin lines) onto the session's steering queue, so the agent loop splices
// it between tool batches while the run is live. A regular file is read
// synchronously before the run starts — its lines are queued in order and
// drain at the first tool-batch boundary. "-" streams stdin from a goroutine
// so an external producer can steer the run while it is in flight.
func pumpExecSteering(sess *engine.Session, path string) error {
	if sess == nil {
		return nil
	}
	sq := sess.Persistence().Steering()
	if sq == nil {
		// Engine session without a steering surface: nothing to feed.
		return nil
	}
	if path == "-" {
		go pumpSteerReader(sq, os.Stdin)
		return nil
	}
	f, err := os.Open(path) // #nosec G304 -- operator-supplied CLI path
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	pumpSteerReader(sq, f)
	return nil
}

// pumpSteerReader enqueues each non-empty line of r as one steering message.
func pumpSteerReader(sq *streaming.SteeringQueue, r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), steerMaxLineBytes)
	for sc.Scan() {
		if msg := strings.TrimSpace(sc.Text()); msg != "" {
			sq.Enqueue(streaming.SteeringMessage{Content: msg})
		}
	}
}

// --- GitHub Actions integration ---------------------------------------------

// GHAMode is the operating mode derived from a GitHub Actions event.
type GHAMode string

const (
	// GHAModeNone means we are not running inside GitHub Actions.
	GHAModeNone GHAMode = ""
	// GHAModeInteractive is used when a human mentioned @reflect in a comment and
	// expects a conversational reply.
	GHAModeInteractive GHAMode = "interactive"
	// GHAModeAutomation is used for label/issue triggers where reflect should act
	// autonomously on the issue/PR body.
	GHAModeAutomation GHAMode = "automation"
)

// ghMention is the trigger token that promotes an event to interactive mode.
const ghMention = "@reflect"

// ghTrustedAssociations are the GitHub author_association values that identify
// a repository insider. Everyone else (CONTRIBUTOR, FIRST_TIME_CONTRIBUTOR,
// NONE, …) is treated as untrusted external input.
var ghTrustedAssociations = map[string]bool{
	"OWNER":        true,
	"MEMBER":       true,
	"COLLABORATOR": true,
}

// GHAContext captures the relevant fields parsed from the GitHub Actions
// environment and event payload.
type GHAContext struct {
	Active            bool    // GITHUB_ACTIONS == "true"
	EventName         string  // GITHUB_EVENT_NAME
	Mode              GHAMode // resolved operating mode
	Prompt            string  // event-derived prompt body
	Mention           bool    // whether an @reflect mention was found in a comment
	AuthorAssociation string  // GitHub author_association of the triggering actor
	Trusted           bool    // author is a repo insider (or explicitly trusted)
}

// limitUnattended decides what a run without a user may do: what --auto or the
// settings say. Text that an outsider wrote in a GitHub event must not make the
// agent write files or run commands, so such a run gets the strictest level.
// Maintainers can opt out of that with REFLECT_GHA_TRUST_EVENT=1.
func limitUnattended(sess *engine.Session, gha GHAContext) {
	perms := sess.PermSvc()
	if execAutoLevel != "" {
		perms.SetAutonomy(execAutoLevel.level())
	}
	const ceiling = safety.AutonomyManual
	if gha.Active && !gha.Trusted && perms.RuntimeState().Autonomy > ceiling {
		fmt.Fprintf(os.Stderr, "%s\n", auditTint(fmt.Sprintf("reflect: untrusted GitHub event (author_association=%q); capping autonomy at %s", gha.AuthorAssociation, ceiling), warnAmber))
		perms.SetAutonomy(ceiling)
	}
	// Nobody can approve anything here: a call that needs it is refused.
	perms.SetClassifierUnattended(true)
	perms.SetPermissionFn(nil)
}

// detectGitHubActions inspects the GitHub Actions environment and the event
// payload at GITHUB_EVENT_PATH to decide between interactive and automation
// mode. It returns a context whose Active field is false when not running under
// GitHub Actions (in which case the caller should keep the original prompt).
//
// getenv and readFile are injected for testability; pass os.Getenv and
// os.ReadFile in production.
func detectGitHubActions(getenv func(string) string, readFile func(string) ([]byte, error)) GHAContext {
	ctx := GHAContext{}
	if getenv("GITHUB_ACTIONS") != "true" {
		return ctx
	}
	ctx.Active = true
	ctx.EventName = getenv("GITHUB_EVENT_NAME")

	var payload map[string]interface{}
	if path := getenv("GITHUB_EVENT_PATH"); path != "" {
		if data, err := readFile(path); err == nil {
			_ = json.Unmarshal(data, &payload)
		}
	}

	commentBody := ghCommentBody(payload)
	ctx.Mention = strings.Contains(strings.ToLower(commentBody), ghMention)

	// Trust signal: GitHub reports the actor's relationship to the repo.
	// Only insiders are trusted to drive high-autonomy tool use; content
	// from outside contributors is untrusted (prompt-injection surface).
	// REFLECT_GHA_TRUST_EVENT=1 lets a maintainer opt into trusting all events.
	ctx.AuthorAssociation = ghAuthorAssociation(payload)
	ctx.Trusted = ghTrustedAssociations[strings.ToUpper(strings.TrimSpace(ctx.AuthorAssociation))] ||
		ghTrustEventOverride(getenv)

	switch ctx.EventName {
	case "issue_comment", "pull_request_review_comment":
		if ctx.Mention {
			ctx.Mode = GHAModeInteractive
			ctx.Prompt = ghStripMention(commentBody)
			return ctx
		}
		// A comment without a mention is treated as automation against the
		// comment body so the action can still be invoked deliberately.
		ctx.Mode = GHAModeAutomation
		ctx.Prompt = strings.TrimSpace(commentBody)
		return ctx
	case "workflow_dispatch", "workflow_call":
		ctx.Mode = GHAModeAutomation
		if p := ghWorkflowDispatchPrompt(payload); p != "" {
			ctx.Prompt = p
		} else {
			ctx.Prompt = ghIssueBody(payload)
		}
		return ctx
	default:
		// issues, pull_request, schedule, etc.
		ctx.Mode = GHAModeAutomation
		ctx.Prompt = ghIssueBody(payload)
		return ctx
	}
}

// ghTrustEventOverride reports whether the maintainer has opted into
// trusting GitHub Actions event content regardless of author association.
func ghTrustEventOverride(getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv("REFLECT_GHA_TRUST_EVENT"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// ghAuthorAssociation extracts the author_association from the triggering
// object (comment, then issue, then pull_request).
func ghAuthorAssociation(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	for _, key := range []string{"comment", "issue", "pull_request", "review"} {
		if obj, ok := payload[key].(map[string]interface{}); ok {
			if assoc, ok := obj["author_association"].(string); ok && assoc != "" {
				return assoc
			}
		}
	}
	return ""
}

// ghCommentBody extracts the comment text from an issue_comment or
// pull_request_review_comment payload.
func ghCommentBody(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	if c, ok := payload["comment"].(map[string]interface{}); ok {
		if body, ok := c["body"].(string); ok {
			return body
		}
	}
	return ""
}

// ghIssueBody extracts a title + body prompt from an issues or pull_request
// payload, falling back to the comment body.
func ghIssueBody(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	for _, key := range []string{"issue", "pull_request"} {
		if obj, ok := payload[key].(map[string]interface{}); ok {
			title, _ := obj["title"].(string)
			body, _ := obj["body"].(string)
			combined := strings.TrimSpace(title + "\n\n" + body)
			if combined != "" {
				return combined
			}
		}
	}
	return strings.TrimSpace(ghCommentBody(payload))
}

// ghWorkflowDispatchPrompt extracts a prompt from a workflow_dispatch (or
// workflow_call) event payload. GitHub delivers the caller-provided inputs
// under the `inputs` key; the conventional field is `prompt`, but we also
// accept `message` for workflows that use that name.
func ghWorkflowDispatchPrompt(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	inputs, ok := payload["inputs"].(map[string]interface{})
	if !ok || inputs == nil {
		return ""
	}
	for _, key := range []string{"prompt", "message", "task"} {
		if v, ok := inputs[key].(string); ok {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// ghStripMention removes the leading @reflect mention from a comment so the
// remaining text becomes the prompt.
func ghStripMention(body string) string {
	out := body
	// indexFold returns a byte span in the original string, so removing the
	// mention never splits a multi-byte rune that precedes it in the body.
	if idx, matchLen := indexFold(out, ghMention); idx >= 0 {
		out = out[:idx] + out[idx+matchLen:]
	}
	return strings.TrimSpace(out)
}

// --- Skill dispatch ---------------------------------------------------------

// skillRunner resolves and renders a skill into a prompt prefix. It is an
// interface so tests can substitute a mock implementation.
type skillRunner interface {
	// Run returns the rendered skill content for the given skill name, or an
	// error if the skill cannot be found.
	Run(name string) (string, error)
}

// pluginSkillRunner is the production skillRunner backed by Reflect skill storage.
type pluginSkillRunner struct{}

func (pluginSkillRunner) Run(name string) (string, error) {
	skills := plugin.AvailableSmartSkills("")
	for _, s := range skills {
		if strings.EqualFold(s.Name, name) {
			return fmt.Sprintf("[Skill: %s]\n\n%s", s.Name, s.Content), nil
		}
	}
	return "", fmt.Errorf("skill %q not found (run `reflect skills` to list available skills)", name)
}

// defaultSkillRunner is overridable in tests.
var defaultSkillRunner skillRunner = pluginSkillRunner{}

// isSkillDispatch reports whether a resolved prompt is a slash-command skill
// invocation (e.g. "/deep-research foo bar").
func isSkillDispatch(prompt string) bool {
	p := strings.TrimSpace(prompt)
	return strings.HasPrefix(p, "/") && len(p) > 1 && !strings.HasPrefix(p, "//")
}

func expandExecSkill(prompt string) (string, error) {
	if !isSkillDispatch(prompt) {
		return prompt, nil
	}
	if !harnessEnabled("extensions.skill-invocations") {
		return "", fmt.Errorf("skill invocations are disabled by harness profile %q", harnessName())
	}
	return dispatchSkill(defaultSkillRunner, prompt)
}

// parseSkillInvocation splits a "/name arg1 arg2" prompt into the skill name
// and trailing argument string.
func parseSkillInvocation(prompt string) (name, args string) {
	p := strings.TrimSpace(prompt)
	p = strings.TrimPrefix(p, "/")
	fields := strings.SplitN(p, " ", 2)
	name = strings.TrimSpace(fields[0])
	if len(fields) > 1 {
		args = strings.TrimSpace(fields[1])
	}
	return name, args
}

// dispatchSkill renders a slash-command prompt into an expanded prompt by
// resolving the named skill through the runner and appending any user args.
func dispatchSkill(runner skillRunner, prompt string) (string, error) {
	name, args := parseSkillInvocation(prompt)
	if name == "" {
		return "", fmt.Errorf("empty skill name in %q", prompt)
	}
	rendered, err := runner.Run(name)
	if err != nil {
		return "", err
	}
	if args != "" {
		return rendered + "\n\nArguments: " + args, nil
	}
	return rendered, nil
}

func createExecWorktree(repoDir, baseBranch, branch string) (string, error) {
	wtPath, err := os.MkdirTemp("", "reflect-worktree-*")
	if err != nil {
		return "", err
	}

	gitCmd := exec.CommandContext(context.Background(), "git", "worktree", "add", "-b", branch, wtPath, baseBranch) // #nosec G204 -- fixed command 'git' with args, not user-controlled binary
	gitCmd.Dir = repoDir
	if errOut, err := gitCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%s: %w", strings.TrimSpace(string(errOut)), err)
	}
	return wtPath, nil
}

// cleanupExecWorktree removes the run's worktree unless it holds uncommitted
// work, which exists nowhere else. Without --force git makes that check.
// Commits stay on the branch either way.
func cleanupExecWorktree(repoDir, wtPath, branch string) {
	if wtPath == "" {
		return
	}
	cmd := exec.CommandContext(context.Background(), "git", "worktree", "remove", wtPath) // #nosec G204 -- fixed git executable
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "reflect: kept worktree %s (branch %s): %s\n", wtPath, branch, strings.TrimSpace(string(out)))
	}
}

// randomHex returns a hex-encoded string of n random bytes.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// --- Best-of-N fan-out -------------------------------------------------------

// fanoutAttempt is one best-of-N run's outcome.
type fanoutAttempt struct {
	Attempt    int      `json:"attempt"`
	Branch     string   `json:"branch"`
	Worktree   string   `json:"worktree"`
	OK         bool     `json:"ok"`
	SessionID  string   `json:"session_id,omitempty"`
	Response   string   `json:"response_tail,omitempty"`
	TokensIn   int      `json:"tokens_in,omitempty"`
	TokensOut  int      `json:"tokens_out,omitempty"`
	CostUSD    *float64 `json:"cost_usd"`
	TurnsTaken int      `json:"turns_taken"`
	Duration   string   `json:"duration"`
	Model      string   `json:"model,omitempty"`
	Error      string   `json:"error,omitempty"`
	Setup      string   `json:"setup,omitempty"` // worktree setup-hook outcome
}

// runExecFanout runs the same prompt in N sequentially-executed, isolated
// worktrees and prints a comparison report. Worktrees are deliberately KEPT
// (never cleaned up) so the user can diff branches and merge the winner —
// quality judgment stays with the human.
func runExecFanout(prompt string, n int, gha GHAContext) error {
	if n > 5 {
		n = 5 // bounded: each attempt is a full agent run
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve cwd: %w", err)
	}
	base := getCurrentBranch(cwd)
	start := time.Now()

	attempts := make([]fanoutAttempt, 0, n)
	anyOK := false
	for i := 1; i <= n; i++ {
		fmt.Fprintf(os.Stderr, "\n%s\n", auditTint(fmt.Sprintf("=== fanout attempt %d/%d ===", i, n), infoSky))
		att := fanoutAttempt{Attempt: i}

		branch := fmt.Sprintf("reflect-exec/%d-fanout%d-%s", start.UnixMilli(), i, randomHex(4))
		wtPath, wtErr := createExecWorktree(cwd, base, branch)
		if wtErr != nil {
			att.Error = fmt.Sprintf("worktree: %v", wtErr)
			attempts = append(attempts, att)
			continue
		}
		att.Branch = branch
		att.Worktree = wtPath
		att.Setup = runFanoutSetupHook(cwd, wtPath).Outcome

		origWd, wdErr := os.Getwd()
		if wdErr != nil {
			origWd = cwd
		}
		if chdirErr := os.Chdir(wtPath); chdirErr != nil {
			att.Error = fmt.Sprintf("chdir: %v", chdirErr)
			attempts = append(attempts, att)
			continue
		}

		attemptStart := time.Now()
		res, runErr := execOnceInWorktree(prompt, i, gha)
		if chdirErr := os.Chdir(origWd); chdirErr != nil {
			if att.Error == "" {
				att.Error = "restore cwd: " + chdirErr.Error()
			}
		}
		if res != nil {
			att.OK = res.ExitCode == 0 && runErr == nil
			att.SessionID = res.SessionID
			att.TokensIn = res.TokensIn
			att.TokensOut = res.TokensOut
			att.CostUSD = res.CostUSD
			att.TurnsTaken = res.TurnsTaken
			att.Duration = time.Since(attemptStart).Round(time.Millisecond).String()
			att.Model = res.Model
			tail := res.Response
			if len(tail) > 400 {
				tail = toolsafety.TruncateToUTF8Boundary(tail, 400) + "…"
			}
			att.Response = tail
		}
		if runErr != nil && att.Error == "" {
			att.Error = runErr.Error()
		}
		if att.OK {
			anyOK = true
		}
		attempts = append(attempts, att)
	}

	// Structured compare evidence (diffstat, verify, conflicts, ranked
	// recommendation). HumanRequired is always true: no auto-merge, ever.
	compare := buildFanoutCompare(context.Background(), cwd, base, attempts, execFanoutVerify)
	if execOutputFormat == "json" || execJSON {
		out := map[string]interface{}{
			"mode":     "fanout",
			"base":     base,
			"attempts": attempts,
			"compare":  compare,
			"any_ok":   anyOK,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return err
		}
	} else {
		printFanoutCompare(compare)
	}

	// Completion notification (Orca's "know when your agent finishes"),
	// best-effort and only when a channel is configured.
	title := fmt.Sprintf("Fan-out finished: %d/%d attempts succeeded", countOK(attempts), n)
	_ = notify.SendCompletion(notify.Completion{
		Title: title, Source: "reflect exec --fanout", OK: anyOK, Body: fanoutSummaryLines(attempts),
	})

	if !anyOK {
		return &ExitCodeError{Code: 1}
	}
	return nil
}

func countOK(attempts []fanoutAttempt) int {
	n := 0
	for _, a := range attempts {
		if a.OK {
			n++
		}
	}
	return n
}

func fanoutSummaryLines(attempts []fanoutAttempt) string {
	lines := make([]string, 0, len(attempts))
	for _, a := range attempts {
		status := "ok"
		if !a.OK {
			status = "failed"
			if a.Error != "" {
				status += ": " + a.Error
			}
		}
		lines = append(lines, fmt.Sprintf("#%d %s [%s]", a.Attempt, status, a.Branch))
	}
	return strings.Join(lines, "\n")
}

// printFanoutReport is superseded by printFanoutCompare (exec_fanout_compare.go)
// which renders workspace.FormatCompareReport plus cleanup hints.

// execOnceInWorktree runs the full single-attempt pipeline (settings → system
// prompt → registry → session → stream) inside the current working directory
// (expected to be the attempt's worktree) and returns the structured result.
// Stream events are captured rather than printed so N attempts do not interleave.
func execOnceInWorktree(prompt string, attemptIdx int, gha GHAContext) (*ExecResult, error) {
	settings := reflectconfig.LoadSettings()

	systemPrompt, err := buildSystemPrompt()
	if err != nil {
		return nil, err
	}
	agentModel := ""
	if execAgent != "" {
		agentDef, lookupErr := agents.Get(execAgent)
		if lookupErr != nil {
			return nil, fmt.Errorf("agent %q: %w", execAgent, lookupErr)
		}
		systemPrompt = agentDef.Prompt + "\n\n" + systemPrompt
		agentModel = agentDef.Model
	}
	effectiveModel, effectiveProvider := effectiveModelAndProvider(settings, firstNonEmptyTrimmed(agentModel, execModel))

	registry, err := defaultRegistry(settings)
	if err != nil {
		return nil, err
	}
	sess, cfgErr := newConfiguredReflectSession(settings, effectiveProvider, effectiveModel, systemPrompt, registry, logger.New(io.Discard, logger.Error), execMaxTurns)
	if cfgErr != nil {
		return nil, cfgErr
	}
	if _, err := os.Getwd(); err != nil {
		return nil, fmt.Errorf("resolve project directory: %w", err)
	}

	limitUnattended(sess, gha)

	sessionID := fmt.Sprintf("exec-fanout%d-%d-%s", attemptIdx, time.Now().UnixMilli(), randomHex(4))
	sess.SetPersistID(sessionID)
	sess.AddUser(prompt)

	// Apply the same mid-run steering as the single-run path so --steer-file
	// does not silently no-op under --fanout.
	if execSteerFile != "" {
		if steerErr := pumpExecSteering(sess, execSteerFile); steerErr != nil {
			return nil, fmt.Errorf("--steer-file: %w", steerErr)
		}
	}

	ctx := context.Background()
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	events, err := sess.Stream(ctx)
	if err != nil {
		return nil, fmt.Errorf("stream: %w", err)
	}

	var response strings.Builder
	var totalIn, totalOut, turns int
	var execErr, stopReason string
	for ev := range events {
		switch ev.Type {
		case "content":
			response.WriteString(ev.Content)
		case "usage":
			if ev.Usage != nil {
				totalIn += ev.Usage.PromptTokens
				totalOut += ev.Usage.CompletionTokens
				turns++
			}
		case "error":
			execErr = ev.Content
		case "done":
			if err := ev.Incomplete(); err != nil && execErr == "" {
				execErr, stopReason = err.Error(), string(ev.StopReason)
			}
		}
	}

	exitCode := 0
	if execErr != "" {
		exitCode = runFailed("", execErr).Code
	}
	if !execEphemeral {
		if err := persistExecSession(&session.Session{ID: sessionID}, sess); err != nil {
			return nil, err
		}
	}
	return &ExecResult{
		SessionID:  sessionID,
		Response:   response.String(),
		ExitCode:   exitCode,
		TokensIn:   totalIn,
		TokensOut:  totalOut,
		CostUSD:    knownCost(sess),
		TurnsTaken: turns,
		Model:      effectiveModel,
		Error:      execErr,
		StopReason: stopReason,
	}, nil
}
