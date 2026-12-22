package mission

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/textutil"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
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
	sess.Tools().SetWorkingDir(workDir)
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
	return func(ctx context.Context, feature *Feature, missionDir string, cfg Config) (*Handoff, error) {
		// The branch of a failed attempt is deleted with its worktree. The one
		// of a finished feature is its result, and a fix works on the branch
		// that it repairs.
		discardBranch := feature.Branch
		if branchExists(ctx, cfg.RepoDir, feature.Branch) {
			discardBranch = ""
		}
		// Create worktree for isolation
		wtPath, err := createWorktree(ctx, cfg.RepoDir, cfg.BaseBranch, feature.Branch)
		if err != nil {
			return nil, fmt.Errorf("worktree: %w", err)
		}
		// Use a detached context for cleanup so that cancellation of the
		// mission context (Ctrl-C, timeout) does not kill the cleanup
		// command. Without this, git worktree remove is killed before it
		// runs and the worktree leaks on disk permanently (C4 fix).
		keepWorktree := false
		defer func() {
			if !keepWorktree {
				removeWorktreeDetached(cfg.RepoDir, wtPath, discardBranch)
			}
		}()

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
				fmt.Fprintf(os.Stderr, "--- setup hook output ---\n%s\n--- end setup hook output ---\n", setupRes.Output)
			}
		}

		// Build the worker prompt
		workerPrompt := fmt.Sprintf(
			"You are working on feature: %s\n\nDescription: %s\n\nExpected behavior: %s\n\n"+
				"Working directory: %s\n\nComplete this feature. Make all necessary code changes, "+
				"then run tests. When done, commit your changes with a descriptive message.",
			feature.ID, feature.Description, feature.ExpectedBehavior, wtPath,
		)

		// Transcript resume: check for an existing transcript for this feature.
		tpath := TranscriptPath(missionDir, feature.ID)
		existingHandoff := checkExistingTranscript(tpath)
		if existingHandoff != nil {
			// Already completed in a previous run — reuse the handoff.
			return existingHandoff, nil
		}

		// Create engine session with tools
		sess, err := cfg.newWorkerSession(ctx, provider, model, systemPrompt, wtPath, baseWorkerTools())
		if err != nil {
			return nil, err
		}
		// Attribute this worker's usage-ledger records to the mission and
		// feature (per-helper cost reporting), charging quotas to the
		// canonical project key rather than the ephemeral worktree.
		sess.SetUsageAttribution(workerUsageAttribution(cfg, "worker:"+feature.ID, wtPath))

		// Configure for autonomous operation
		level := safety.AutonomyLevel(cfg.AutonomyLevel)
		if level < safety.AutonomyFull {
			level = safety.AutonomyFull
		}
		sess.PermSvc().SetAutonomy(level)
		// DSH 2.4: Pin child approval policy to never (deny interactive asks deterministically).
		sess.PermSvc().SetAskUserFn(func(question string) (string, error) {
			return "", fmt.Errorf("delegated worker cannot prompt user for interactive input")
		})
		if setErr := sess.SetMaxTurns(30); setErr != nil {
			return nil, fmt.Errorf("set max turns: %w", setErr)
		}

		// Auto-approve everything in mission workers unless a human approval
		// gate is configured: risky calls (network, destructive file ops)
		// block until the operator responds. The gate's Await uses the worker
		// ctx, so mission cancellation still unblocks it.
		sess.SetPermissionFn(func(req safety.PermissionRequest) {
			if cfg.ApprovalGate != nil && req.Response != nil {
				if err := cfg.ApprovalGate.Check(ctx, req.ToolName, req.Summary); err != nil {
					req.Response <- false
					return
				}
			}
			if req.Response != nil {
				req.Response <- true
			}
		})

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
		for ev := range events {
			switch ev.Type {
			case "error":
				streamErr = fmt.Errorf("worker model turn: %s", ev.Content)
			case "done":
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

		if streamErr != nil {
			return nil, streamErr
		}

		// The worktree goes away, so commit what the worker did not.
		if _, err := engine.CommitWorktree(ctx, wtPath, fmt.Sprintf("mission(%s): %s", feature.ID, feature.Description)); err != nil {
			keepWorktree = true
			return nil, fmt.Errorf("worker left uncommitted changes in %s: %w", wtPath, err)
		}
		discardBranch = ""
		commitID := getLastCommit(ctx, wtPath)
		filesChanged := getChangedFiles(ctx, wtPath, cfg.BaseBranch)
		testsPassed := runTests(ctx, wtPath)

		handoff := &Handoff{
			CommitID:     commitID,
			RepoPath:     wtPath,
			Summary:      truncate(response.String(), 500),
			FilesChanged: filesChanged,
			TestsPassed:  testsPassed,
		}

		// Reflexion (arXiv 2303.11366): persist a structured failure record so
		// a later retry or reviewer knows what went wrong and what to try next.
		// Recording is best-effort and never fails the worker.
		if !testsPassed {
			store := NewReflexionStore(missionDir)
			_ = store.Record(Reflect(feature, handoff, attemptFromBranch(feature.Branch)))
		}

		// Mark the transcript complete with the handoff result.
		_ = writer.MarkComplete(handoff)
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
		// No branch: this judges the handed-off commit and leaves the
		// feature's branch alone.
		wtPath, err := createWorktree(ctx, cfg.RepoDir, cfg.BaseBranch, "")
		if err != nil {
			return nil, fmt.Errorf("worktree: %w", err)
		}
		// Detached-context cleanup (M6): the old `defer removeWorktree(ctx,...)`
		// used the caller's cancellable context, so a cancelled mission killed
		// `git worktree remove` before it ran and the worktree leaked on disk
		// permanently.
		defer removeWorktreeDetached(cfg.RepoDir, wtPath, "")

		validationPrompt := fmt.Sprintf(
			"You are validating the implementation of feature: %s\n\nDescription: %s\n\n"+
				"Expected behavior: %s\n\nWorking directory: %s\n\n"+
				"You are READ-ONLY: you can read, search, and list files but cannot modify, "+
				"write, or run shell commands. Inspect the code against the expected behavior "+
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

		level := safety.AutonomyLevel(cfg.AutonomyLevel)
		if level < safety.AutonomyFull {
			level = safety.AutonomyFull
		}
		sess.PermSvc().SetAutonomy(level)
		if setErr := sess.SetMaxTurns(30); setErr != nil {
			return nil, fmt.Errorf("set max turns: %w", setErr)
		}
		sess.SetPermissionFn(func(req safety.PermissionRequest) {
			if req.Response != nil {
				req.Response <- true
			}
		})

		sess.AddUser(validationPrompt)

		events, err := sess.Stream(ctx)
		if err != nil {
			return nil, fmt.Errorf("stream: %w", err)
		}

		var response strings.Builder
		var streamErr error
		for ev := range events {
			switch ev.Type {
			case "content":
				response.WriteString(ev.Content)
			case "error":
				streamErr = fmt.Errorf("validation model turn: %s", ev.Content)
			case "done":
				if err := ev.Incomplete(); err != nil {
					streamErr = fmt.Errorf("validation model turn: %w", err)
				}
			}
		}
		if streamErr != nil {
			return nil, streamErr
		}

		return &Handoff{
			RepoPath: wtPath,
			Summary:  truncate(response.String(), 500),
		}, nil
	}
}

// createWorktree checks out branch, created from baseBranch unless it exists, in
// a temporary directory. Without a branch it checks out baseBranch detached.
func createWorktree(ctx context.Context, repoDir, baseBranch, branch string) (string, error) {
	dir, err := exec.CommandContext(ctx, "mktemp", "-d").Output()
	if err != nil {
		return "", err
	}
	wtPath := strings.TrimSpace(string(dir))

	args := []string{"worktree", "add", "-b", branch, wtPath, baseBranch}
	switch {
	case branch == "":
		args = []string{"worktree", "add", "--detach", wtPath, baseBranch}
	case branchExists(ctx, repoDir, branch):
		// A fix goes on where the branch ends, and a leaked branch must
		// not make every retry fail (H9).
		args = []string{"worktree", "add", wtPath, branch}
	}
	// #nosec G204 -- binary is the fixed string "git"; branch/wtPath/baseBranch come from internal mission state, not raw external input
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		// Clean up the temp directory created by mktemp so it doesn't
		// leak on disk when git worktree add fails (C5 fix).
		_ = os.RemoveAll(wtPath)
		return "", fmt.Errorf("%s: %w", strings.TrimSpace(string(out)), err)
	}
	return wtPath, nil
}

func branchExists(ctx context.Context, repoDir, branch string) bool {
	cmd := exec.CommandContext(ctx, "git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch) // #nosec G204 -- fixed git executable
	cmd.Dir = repoDir
	return cmd.Run() == nil
}

// removeWorktreeDetached removes a git worktree using a fresh, non-cancellable
// context with a generous timeout. This ensures cleanup runs even when the
// mission context was cancelled (C4 fix). A non-empty branch is deleted
// afterwards (best-effort) so retries never collide with a leaked branch (H9).
// The original removeWorktree used the caller's context, which meant a
// cancelled mission would kill the cleanup command before it could run,
// leaking the worktree directory permanently.
func removeWorktreeDetached(repoDir, wtPath, branch string) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	removeWorktree(cleanupCtx, repoDir, wtPath)
	if branch == "" {
		return
	}
	// #nosec G204 -- binary is the fixed string "git"; branch comes from internal mission state
	del := exec.CommandContext(cleanupCtx, "git", "branch", "-D", branch)
	del.Dir = repoDir
	if out, err := del.CombinedOutput(); err != nil && !strings.Contains(string(out), "not found") {
		fmt.Fprintf(os.Stderr, "warning: failed to delete mission branch %s: %v\n", branch, err)
	}
}

func removeWorktree(ctx context.Context, repoDir, wtPath string) {
	cmd := exec.CommandContext(ctx, "git", "worktree", "remove", "--force", wtPath) // #nosec G204 -- fixed git executable
	cmd.Dir = repoDir
	if err := cmd.Run(); err != nil {
		// Best-effort: if git worktree remove fails (e.g. the worktree
		// metadata is already gone), still try to remove the directory
		// itself so we don't leak the temp dir from mktemp.
		_ = os.RemoveAll(wtPath)
		fmt.Fprintf(os.Stderr, "warning: failed to remove worktree %s: %v\n", wtPath, err)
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
	return cmd.Run() == nil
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
