package mission

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/textutil"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
	"github.com/GrayCodeAI/reflect/internal/workspace"
)

// WorkerSessionFactory creates an independent session for a feature. Allowed
// contains the tools permitted by the role, including the read-only validator.
type WorkerSessionFactory func(ctx context.Context, provider, model, prompt string, allowed []tool.Tool) (*engine.Session, error)

func (cfg Config) newWorkerSession(ctx context.Context, provider, model, prompt, workDir string, allowed []tool.Tool) (*engine.Session, error) {
	if cfg.WorkerModel != "" {
		model = cfg.WorkerModel
	}
	var sess *engine.Session
	if cfg.SessionFactory != nil {
		var err error
		sess, err = cfg.SessionFactory(ctx, provider, model, prompt, allowed)
		if err != nil {
			return nil, fmt.Errorf("mount mission worker: %w", err)
		}
	} else {
		selection := reflectconfig.EffectiveSelection(ctx, reflectconfig.SelectionOptions{ProviderOverride: provider, ModelOverride: model})
		sess = engine.NewReflectSession(ctx, selection, provider, model, prompt, tool.NewRegistry(allowed...))
	}
	sess.SetWorkingDir(workDir)
	sess.SetAllowedDirs([]string{workDir})
	// P1-11/G17: draw the per-worker budget from the mission's UsageLimits
	// settings (mapped into Config by the cmd layer). No-op when unset.
	// The hard axes (steps/tokens) are unchanged; the quota axes join
	// them so a quota-only config also installs the persisted quota
	// store on worker sessions. Workers charge quotas to the canonical
	// project key (see workerUsageAttribution), not this workDir.
	limits := engine.UsageLimits{
		MaxSteps:            cfg.PerWorkerMaxSteps,
		TokenBudget:         cfg.PerWorkerTokenBudget,
		ProjectTokenQuota:   cfg.PerWorkerProjectTokenQuota,
		ProjectCostQuotaUSD: cfg.PerWorkerProjectCostQuotaUSD,
		AgentTokenQuota:     cfg.PerWorkerAgentTokenQuota,
		AgentCostQuotaUSD:   cfg.PerWorkerAgentCostQuotaUSD,
		QuotaWindow:         cfg.PerWorkerQuotaWindow,
		QuotaPath:           cfg.QuotaPath,
	}
	if limits.HardEnabled() || limits.QuotaEnabled() {
		_ = sess.SetUsageLimits(limits)
	}
	return sess, nil
}

// canonicalQuotaProjectKey resolves the mission's canonical per-project
// quota key: an explicit QuotaProjectKey override wins, otherwise the
// source repo root (RepoDir) canonicalised. Empty when the config carries
// neither (configs built outside the cmd mission path), in which case
// sessions fall back to WorkingDir()-keying as before.
func (cfg Config) canonicalQuotaProjectKey() string {
	if key := strings.TrimSpace(cfg.QuotaProjectKey); key != "" {
		return engine.CanonicalQuotaProjectKey(key)
	}
	return engine.CanonicalQuotaProjectKey(cfg.RepoDir)
}

// workerUsageAttribution builds the usage attribution stamped on a worker
// or validator session: the canonical project quota key charges the
// source repo regardless of the ephemeral worktree the session runs in,
// while WorktreePath travels as secondary ledger metadata only.
func workerUsageAttribution(cfg Config, subagentID, workDir string) engine.UsageAttribution {
	return engine.UsageAttribution{
		SubagentID:      subagentID,
		MissionID:       cfg.MissionID,
		QuotaProjectKey: cfg.canonicalQuotaProjectKey(),
		WorktreePath:    workDir,
	}
}

// EngineWorker returns a WorkerFunc that runs an actual engine session
// in an isolated git worktree for each feature.
func EngineWorker(provider, model, systemPrompt string) WorkerFunc {
	return func(ctx context.Context, feature *Feature, missionDir string, cfg Config) (result *Handoff, failure error) {
		// Different attempts must never consume the preceding repair's transcript.
		tpath := TranscriptPath(missionDir, feature.Branch)
		if saved := checkExistingTranscript(tpath); saved != nil {
			return saved, nil
		}
		wtPath, err := createWorktree(ctx, cfg.RepoDir, cfg.BaseBranch, feature.Branch)
		if err != nil {
			return nil, fmt.Errorf("worktree: %w", err)
		}
		// Remove only a clean checkout. Keep the branch for review, including
		// on failure. A failed worker must not lose its partial edits.
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if result == nil {
				result = &Handoff{CommitID: getLastCommit(cleanup, wtPath)}
			}
			result.RepoPath = wtPath
			if failure != nil {
				return
			}
			// #nosec G204 -- fixed git executable; paths/refs are internal mission state, not shell-invoked
			cmd := exec.CommandContext(cleanup, "git", "-C", cfg.RepoDir, "worktree", "remove", wtPath)
			if err := procgroup.Run(cmd); err != nil {
				failure = fmt.Errorf("checkout retained for review at %s: %w", wtPath, err)
				return
			}
			result.RepoPath = ""
		}()

		if cfg.trackCheckout != nil {
			if err := cfg.trackCheckout(feature.ID, feature.Branch, cfg.BaseBranch, wtPath); err != nil {
				return nil, fmt.Errorf("save recovery location: %w", err)
			}
		}

		// Worktree setup hook (.reflect/worktree.setup.sh, P1-6): run in the
		// fresh worktree (copy env, install deps). Timeout-bounded inside;
		// failure warns + continues — a broken hook never kills the worker.
		if setupRes, setupErr := workspace.RunWorktreeSetupHook(ctx, cfg.RepoDir, wtPath, workspace.SetupOptions{}); setupErr != nil || setupRes.Failed() {
			detail := setupRes.Detail
			if setupErr != nil {
				detail = setupErr.Error()
			}
			fmt.Fprintf(os.Stderr, "warning: worktree setup hook %s: %s (continuing)\n", setupRes.Outcome, detail)
			if setupRes.Output != "" {
				fmt.Fprintf(os.Stderr, "--- setup hook output ---\n%s\n--- end setup hook output ---\n", verifyloop.Snippet(setupRes.Output, 1500))
			}
		}

		// Build the worker prompt
		workerPrompt := fmt.Sprintf(
			"You are working on feature: %s\n\nDescription: %s\n\nExpected behavior: %s\n\n"+
				"Working directory: %s\n\nComplete this feature. Make all necessary code changes, "+
				"then run tests. When done, commit your changes with a descriptive message.",
			feature.ID, feature.Description, feature.ExpectedBehavior, wtPath,
		)

		// Create engine session with tools
		sess, err := cfg.newWorkerSession(ctx, provider, model, systemPrompt, wtPath, baseWorkerTools())
		if err != nil {
			return nil, err
		}
		// Attribute this worker's usage-ledger records to the mission and
		// feature (per-helper cost reporting), charging quotas to the
		// canonical project key rather than the ephemeral worktree.
		sess.SetUsageAttribution(workerUsageAttribution(cfg, "worker:"+feature.ID, wtPath))

		defer sess.Close()
		configureWorkerPermissions(ctx, sess, cfg)
		if setErr := sess.SetMaxTurns(30); setErr != nil {
			return nil, fmt.Errorf("set max turns: %w", setErr)
		}

		// Transcript resume: if an incomplete transcript exists, load its
		// messages so the session continues from where it left off.
		if resumeMsgs, ok := incompleteTranscriptMessages(tpath); ok && len(resumeMsgs) > 0 {
			sess.LoadMessages(resumeMsgs)
		}

		// Set up transcript persistence for this run.
		writer, err := NewPersistWriter(tpath)
		if err != nil {
			return nil, fmt.Errorf("transcript writer: %w", err)
		}
		defer func() { _ = writer.Close() }()

		// Persist the initial user prompt.
		_ = writer.Write(types.RelayMessage{Role: "user", Content: workerPrompt})
		sess.AddUser(workerPrompt)

		events, err := sess.Stream(ctx)
		if err != nil {
			return nil, fmt.Errorf("stream: %w", err)
		}

		// Collect output and persist assistant content as it streams.
		var response strings.Builder
		var streamErr error
		var finished bool
		for ev := range events {
			switch ev.Type {
			case "error":
				streamErr = fmt.Errorf("worker model turn: %s", ev.Content)
			case "tool_result":
				if ev.ToolReason == engine.ToolReasonPermission || ev.ToolReason == engine.ToolReasonApproval {
					streamErr = fmt.Errorf("%s blocked by policy", ev.ToolName)
				}
			case "done":
				finished = true
				if err := ev.Incomplete(); err != nil {
					streamErr = fmt.Errorf("worker model turn: %w", err)
				}
			case "content":
				response.WriteString(ev.Content)
				_ = writer.Write(types.RelayMessage{Role: "assistant", Content: ev.Content})
			case "tool_use":
				_ = writer.Write(types.RelayMessage{
					Role: "assistant", Content: "",
					ToolUse: []types.ToolCall{{Name: ev.ToolName, ID: ev.ToolID}},
				})
			}
		}

		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if streamErr != nil {
			return nil, streamErr
		}
		if !finished {
			return nil, fmt.Errorf("worker stopped before a completion event")
		}

		commitID := getLastCommit(ctx, wtPath)
		if commitID == "" {
			return nil, fmt.Errorf("cannot resolve worker commit")
		}
		if err := checkWorkerCommit(ctx, wtPath, feature.Branch, commitID); err != nil {
			return nil, err
		}
		base := cfg.BaseBranch
		if cfg.ReviewBase != "" {
			base = cfg.ReviewBase
		}
		filesChanged := getChangedFiles(ctx, wtPath, base)
		testsPassed := !cfg.EnableVerifyPhase && runTests(ctx, wtPath)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		handoff := &Handoff{
			CommitID: commitID, Summary: verifyloop.Snippet(response.String(), 500),
			FilesChanged: filesChanged, TestsPassed: testsPassed,
		}

		// Reflexion (arXiv 2303.11366): persist a structured failure record so
		// a later retry or reviewer knows what went wrong and what to try next.
		// Recording is best-effort and never fails the worker.
		if !cfg.EnableVerifyPhase && !testsPassed {
			store := NewReflexionStore(missionDir)
			_ = store.Record(Reflect(feature, handoff, attemptFromBranch(feature.Branch)))
		}

		// Mark the transcript complete with the handoff result.
		if err := writer.MarkComplete(handoff); err != nil {
			return nil, fmt.Errorf("save worker handoff: %w", err)
		}
		return handoff, nil
	}
}

// checkExistingTranscript returns the handoff from a completed transcript, or
// nil if the transcript does not exist or is incomplete.
func checkExistingTranscript(path string) *Handoff {
	_, handoff, complete, err := LoadTranscript(path)
	if err != nil || !complete || handoff == nil {
		return nil
	}
	return handoff
}

// incompleteTranscriptMessages returns the messages from an incomplete
// transcript (one without a completion marker). Returns false if the transcript
// is missing or complete.
func incompleteTranscriptMessages(path string) ([]types.RelayMessage, bool) {
	exists, complete, err := IsTranscriptComplete(path)
	if err != nil || !exists || complete {
		return nil, false
	}
	msgs, _, _, err := LoadTranscript(path)
	if err != nil {
		return nil, false
	}
	return msgs, true
}

func baseWorkerTools() []tool.Tool {
	return []tool.Tool{
		tool.FileReadTool{},
		tool.FileWriteTool{},
		tool.FileEditTool{},
		tool.BashTool{},
		tool.GrepTool{},
		tool.GlobTool{},
		tool.LSTool{},
	}
}

// readOnlyWorkerTools is the tool set for a read-only validation worker. It
// deliberately omits every mutating tool — no Write, no Edit, and no Bash
// (Bash can mutate the tree via rm/git/etc.) — so the validator cannot change
// the implementation it is judging. This mirrors the two-agent pattern where a
// separate read-only agent validates an implementation worker's output: the
// guarantee comes from the registry, not just the prompt.
func readOnlyWorkerTools() []tool.Tool {
	return []tool.Tool{
		tool.FileReadTool{},
		tool.GrepTool{},
		tool.GlobTool{},
		tool.LSTool{},
	}
}

// ReadOnlyValidationWorker returns a WorkerFunc that reviews an already-produced
// implementation without modifying it. It runs in the same worktree the
// implementation worker committed to (passed via cfg.RepoDir / the handed-off
// branch) using a read-only tool registry, and returns its verdict as the
// Handoff.Summary. It never commits and reports no FilesChanged of its own.
//
// This is the validation half of the implement-then-validate pair: pipeline an
// EngineWorker (implementation) into a ReadOnlyValidationWorker (validation) so
// the agent that writes the code is never the agent that signs off on it.
func ReadOnlyValidationWorker(provider, model, systemPrompt string) WorkerFunc {
	return func(ctx context.Context, feature *Feature, missionDir string, cfg Config) (*Handoff, error) {
		wtPath, err := createWorktree(ctx, cfg.RepoDir, cfg.BaseBranch, "")
		if err != nil {
			return nil, fmt.Errorf("worktree: %w", err)
		}
		defer removeWorktreeDetached(cfg.RepoDir, wtPath, "")

		validationPrompt := fmt.Sprintf(
			"You are validating the implementation of feature: %s\n\nDescription: %s\n\n"+
				"Expected behavior: %s\n\nWorking directory: %s\n\n"+
				"You are READ-ONLY: you can read, search, and list files but cannot modify, "+
				"write, or run shell commands. Use Read or Grep to inspect the code against the expected behavior "+
				"and report, for each acceptance criterion, a concrete PASS or FAIL with the "+
				"file:line evidence you based it on. Do not assume — cite what you actually read.",
			feature.ID, feature.Description, feature.ExpectedBehavior, wtPath,
		)

		sess, err := cfg.newWorkerSession(ctx, provider, model, systemPrompt, wtPath, readOnlyWorkerTools())
		if err != nil {
			return nil, err
		}
		// Attribute the read-only validator's usage-ledger records to the
		// mission and feature (per-helper cost reporting), charging quotas
		// to the canonical project key rather than the ephemeral worktree.
		sess.SetUsageAttribution(workerUsageAttribution(cfg, "validator:"+feature.ID, wtPath))

		defer sess.Close()
		configureWorkerPermissions(ctx, sess, cfg)
		if setErr := sess.SetMaxTurns(30); setErr != nil {
			return nil, fmt.Errorf("set max turns: %w", setErr)
		}

		sess.AddUser(validationPrompt)

		events, err := sess.Stream(ctx)
		if err != nil {
			return nil, fmt.Errorf("stream: %w", err)
		}

		var response strings.Builder
		var streamErr error
		var finished, inspected bool
		for ev := range events {
			switch ev.Type {
			case "content":
				response.WriteString(ev.Content)
			case "error":
				streamErr = fmt.Errorf("validation model turn: %s", ev.Content)
			case "tool_result":
				if ev.ToolState == engine.ToolStateCompleted && (ev.ToolName == "Read" || ev.ToolName == "Grep") {
					inspected = true
				}
				if ev.ToolReason == engine.ToolReasonPermission || ev.ToolReason == engine.ToolReasonApproval {
					streamErr = fmt.Errorf("%s blocked by policy", ev.ToolName)
				}
			case "done":
				finished = true
				if err := ev.Incomplete(); err != nil {
					streamErr = fmt.Errorf("validation model turn: %w", err)
				}
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if streamErr != nil {
			return nil, streamErr
		}
		if !finished {
			return nil, fmt.Errorf("worker stopped before a completion event")
		}

		if !inspected {
			return nil, fmt.Errorf("validator returned no file inspection evidence")
		}
		return &Handoff{
			// Evaluate the whole report. A late FAIL must not be clipped.
			Summary: response.String(),
		}, nil
	}
}

func configureWorkerPermissions(ctx context.Context, sess *engine.Session, cfg Config) {
	sess.PermSvc().SetBoundedAutonomy(safety.AutonomyLevel(cfg.AutonomyLevel))
	sess.PermSvc().SetAskUserFn(func(string) (string, error) {
		return "", fmt.Errorf("mission workers cannot prompt for input")
	})
	// Background workers have no terminal. An interactive request needs
	// an actual operator decision, never an implicit approval.
	sess.SetPermissionFn(nil)
	if gate := cfg.ApprovalGate; gate != nil && gate.OnRequest != nil {
		sess.SetPermissionFn(func(req safety.PermissionRequest) {
			if req.Response == nil {
				return
			}
			_, risky := classifyMissionAction(req.ToolName, req.Summary)
			allowed := risky && gate.Check(ctx, req.ToolName, req.Summary) == nil
			select {
			case req.Response <- allowed:
			case <-ctx.Done():
			}
		})
	}
}

func checkWorkerCommit(ctx context.Context, dir, branch, commit string) error {
	// #nosec G204 -- fixed git executable; paths/refs are internal mission state, not shell-invoked
	ref, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--verify", "refs/heads/"+branch).Output()
	if err != nil || strings.TrimSpace(string(ref)) != commit {
		return fmt.Errorf("worker left its assigned branch")
	}
	// #nosec G204 -- fixed git executable; paths/refs are internal mission state, not shell-invoked
	dirty, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--untracked-files=normal").Output()
	if err != nil || len(dirty) != 0 {
		return fmt.Errorf("worker checkout has uncommitted changes or unreadable status")
	}
	return nil
}

// Empty branch selects an isolated, detached validation checkout. Never
// borrow an existing branch when Git rejects a create request.
func createWorktree(ctx context.Context, repoDir, baseBranch, branch string) (string, error) {
	parent := ""
	if branch != "" {
		parent = filepath.Join(storage.StateDir(), "mission-worktrees")
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return "", err
		}
	}
	dir, err := os.MkdirTemp(parent, "reflect-worker-")
	if err != nil {
		return "", err
	}
	args := []string{"--no-replace-objects", "worktree", "add"}
	if branch == "" {
		args = append(args, "--detach")
	} else {
		args = append(args, "-b", branch)
	}
	// #nosec G204 -- fixed git executable; paths/refs are internal mission state, not shell-invoked
	cmd := exec.CommandContext(ctx, "git", append(args, "--", dir, baseBranch)...)
	cmd.Dir = repoDir
	if out, err := procgroup.CombinedOutput(cmd); err != nil {
		_ = os.Remove(dir) // An interrupted checkout may contain files.
		return "", fmt.Errorf("git worktree add at %s: %s: %w", dir, strings.TrimSpace(string(out)), err)
	}
	return dir, nil
}

func removeWorktreeDetached(repoDir, wtPath, branch string) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// #nosec G204 -- fixed git executable; paths/refs are internal mission state, not shell-invoked
	cmd := exec.CommandContext(cleanupCtx, "git", "-C", repoDir, "worktree", "remove", wtPath)
	if err := procgroup.Run(cmd); err != nil {
		fmt.Fprintf(os.Stderr, "warning: checkout kept at %s: %v\n", wtPath, err)
		return
	}
	if branch != "" {
		// #nosec G204 -- fixed git executable; paths/refs are internal mission state, not shell-invoked
		_ = exec.CommandContext(cleanupCtx, "git", "-C", repoDir, "branch", "-d", branch).Run()
	}
}

func getLastCommit(ctx context.Context, dir string) string {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func getChangedFiles(ctx context.Context, dir, baseBranch string) []string {
	// #nosec G204 -- binary is the fixed string "git"; baseBranch comes from internal Config, not raw external input
	cmd := exec.CommandContext(ctx, "git", "diff", "--name-only", baseBranch+"..HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	return lines
}

func runTests(ctx context.Context, dir string) bool {
	cmd := exec.CommandContext(ctx, "go", "test", "./...", "-timeout", "60s")
	cmd.Dir = dir
	return procgroup.Run(cmd) == nil
}

func truncate(s string, max int) string {
	return textutil.TruncateAppend(s, max)
}

// attemptFromBranch extracts the attempt number from an attempt-suffixed
// mission branch ("reflect-mission/<id>/<feat>/attempt-N"), or 0 when the
// branch does not carry an attempt suffix.
func attemptFromBranch(branch string) int {
	idx := strings.LastIndex(branch, "/attempt-")
	if idx < 0 {
		return 0
	}
	n := 0
	for _, c := range branch[idx+len("/attempt-"):] {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}
