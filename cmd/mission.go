package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	mission "github.com/GrayCodeAI/reflect/internal/multiagent"
	"github.com/GrayCodeAI/reflect/internal/observability/logger"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/testrunner"
	"github.com/GrayCodeAI/reflect/internal/textutil"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
	"github.com/spf13/cobra"
)

var (
	missionWorkers int
	missionModel   string
	missionAuto    string
	missionTimeout time.Duration
	missionDryRun  bool
	missionGasp    bool

	missionPRD           bool
	missionVerify        bool
	missionFixRounds     int
	missionVerifyCommand string
)

var missionCmd = &cobra.Command{
	Use:   "mission [prompt]",
	Short: "Run a multi-agent mission (parallel feature execution)",
	Long: `Decompose a task into features and execute them in parallel git worktrees.

Each feature runs in its own worktree with a full engine session.
Results are committed on separate branches for review/merge.

With --from-tasks, features come from the validated task graph. A task's
declared_paths (TaskCreate declared_paths, or metadata declared_paths /
declaredPaths: repo-relative paths/globs it expects to touch) become the
feature's declared paths and are pre-claimed before dispatch, exactly like
planner-JSON declared_paths; tasks without them keep legacy behaviour.

With --prd and --verify the mission runs the full staged goal loop:
a product requirements document per feature, parallel execution,
verification (read-only validator, or --verify-command), and bounded
fix rounds per failed feature. With --verify, successful parallel changes
are also checked together in an isolated checkout. A conflict or failing
combined check stops the mission. Review the result with mission diff ID.

Examples:
  reflect mission "Add auth, rate limiting, and logging to the API"
  reflect mission --workers 6 "Refactor the database layer into 3 services"
  reflect mission --model claude-sonnet-4-6 "Add tests for all untested packages"
  reflect mission --prd --verify "Harden the API and prove it with tests"
  reflect mission --from-tasks --task-session SESSION_ID --dry-run
  reflect mission list
  reflect mission lineage MISSION_ID
  reflect mission recover MISSION_ID --feature feat-1
  reflect mission recheck MISSION_ID --verify-command "go test ./..."`,
	Args: cobra.ArbitraryArgs,
	RunE: runMission,
}

func init() {
	missionCmd.Flags().IntVar(&missionWorkers, "workers", 4, "Max parallel workers")
	missionCmd.Flags().StringVarP(&missionModel, "model", "m", "", "Model for workers")
	missionCmd.Flags().StringVar(&missionAuto, "auto", "full", "Worker autonomy (manual, semi, yolo). Uses saved explicit mode when omitted")
	missionCmd.Flags().DurationVar(&missionTimeout, "timeout", 30*time.Minute, "Mission timeout")
	missionCmd.Flags().BoolVar(&missionDryRun, "dry-run", false, "Plan only, don't execute workers")
	missionCmd.Flags().BoolVar(&missionGasp, "experimental-gasp", false, "Write an experimental GASP-style portable artifact after the run")
	missionCmd.Flags().BoolVar(&missionPRD, "prd", false, "Generate a product requirements document per feature before execution")
	missionCmd.Flags().BoolVar(&missionVerify, "verify", false, "Verify each completed feature and fix failures (read-only validator, or --verify-command)")
	missionCmd.Flags().IntVar(&missionFixRounds, "fix-rounds", 3, "Fix attempts per failed feature after --verify; 0 disables the fix loop")
	missionCmd.Flags().StringVar(&missionVerifyCommand, "verify-command", "", "Command run in each feature's implementation tree; checks exit status and test failures (requires --verify)")
}

func runMission(cmd *cobra.Command, args []string) (outErr error) {
	parent, stop := interruptible(cmd.Context())
	defer stop()
	ctx, cancel := context.WithTimeout(parent, missionTimeout)
	defer cancel()
	defer func() {
		if interrupted := interruptedBy(parent); interrupted != nil {
			outErr = interrupted
		} else if ctx.Err() != nil {
			outErr = ctx.Err()
		}
	}()
	prompt, err := missionPrompt(args)
	if err != nil {
		return err
	}
	if missionTaskSession != "" && !missionFromTasks {
		return fmt.Errorf("--task-session requires --from-tasks")
	}
	if missionFixRounds < 0 || missionWorkers < 1 || missionTimeout <= 0 {
		return fmt.Errorf("workers and timeout must be positive and fix-rounds must be non-negative")
	}
	if strings.TrimSpace(missionVerifyCommand) != "" && !missionVerify {
		return fmt.Errorf("--verify-command requires --verify")
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if engine.ProjectTrust(cwd).Blocked {
		return fmt.Errorf("missions can run project code. Review this repository before running reflect trust add %q", cwd)
	}
	var baseBranch string
	if !missionDryRun {
		head, err := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "HEAD").Output()
		if err != nil {
			return fmt.Errorf("mission requires a Git repository with a committed HEAD: %w", err)
		}
		baseBranch = strings.TrimSpace(string(head))
	}

	settings := reflectconfig.LoadSettings()
	harness, err := activeHarnessPlan()
	if err != nil {
		return err
	}
	effectiveModel, effectiveProvider := effectiveModelAndProvider(settings)
	if missionModel != "" {
		effectiveModel = missionModel
	}

	autonomy := safety.ParseAutonomyLevel(missionAuto)
	if !cmd.Flags().Changed("auto") && settings.AutonomyExplicit {
		autonomy = safety.MigrateLegacyAutonomyValue(settings.Autonomy)
	}

	cfg := mission.Config{
		SessionFactory:    missionSessionFactory(settings, harness),
		MaxWorkers:        missionWorkers,
		WorkerModel:       effectiveModel,
		RepoDir:           cwd,
		BaseBranch:        baseBranch,
		AutonomyLevel:     int(autonomy),
		EnablePRDPhase:    missionPRD,
		EnableVerifyPhase: missionVerify,
		MaxFixAttempts:    missionFixRounds,
		// Family messenger for parent↔worker lifecycle notices. Buckets
		// are sized for a parallel wave reporting to one parent (see
		// internal/multiagent/mission_messenger.go).
		Messenger: mission.NewFamilyMessenger(mission.FamilyMessengerConfig{
			MaxPendingPerAgent: 64,
			RefillPerSec:       5,
			Capacity:           16,
		}),
	}
	applyUsageLimitsToMissionConfig(&cfg, settings)

	m := mission.New(prompt, cfg)
	defer func() {
		if err := m.Cleanup(); err != nil {
			fmt.Fprintf(os.Stderr, "Mission files retained at %s\n", m.Dir)
			outErr = errors.Join(outErr, fmt.Errorf("mission files retained at %s: %w", m.Dir, err))
		}
	}()

	var waves [][]string
	var board *tool.TaskStore
	if missionFromTasks {
		fmt.Printf("%s\n", auditTint(fmt.Sprintf("Mission %s: loading validated task graph...", m.ID), textPrimary))
		board, err = missionTaskBoard(cwd, missionTaskSession)
		if err != nil {
			return fmt.Errorf("load task session: %w", err)
		}
		features, taskWaves, err := missionFeaturesFromTasks(board, m.ID)
		if err != nil {
			return fmt.Errorf("task graph: %w", err)
		}
		m.Features = features
		waves = taskWaves
	} else {
		fmt.Printf("%s\n", auditTint(fmt.Sprintf("Mission %s: planning...", m.ID), textPrimary))
		planFn := func(ctx context.Context, p string) ([]mission.Feature, error) {
			features, err := planWithLLM(ctx, p, effectiveProvider, effectiveModel, settings)
			if err != nil || len(features) > 0 {
				return features, err
			}
			// Retry once with a stricter JSON contract if the first pass yields
			// nothing parseable.
			strictPrompt := p + "\n\nReturn ONLY a JSON array of objects with \"description\" fields."
			return planWithLLM(ctx, strictPrompt, effectiveProvider, effectiveModel, settings)
		}
		if err := m.Plan(ctx, planFn); err != nil {
			return fmt.Errorf("planning: %w", err)
		}
	}

	if len(m.Features) == 0 {
		return fmt.Errorf("planner produced no features")
	}
	fmt.Printf("%s\n", auditTint(fmt.Sprintf("Mission %s: %d features planned", m.ID, len(m.Features)), textPrimary))
	for i, f := range m.Features {
		fmt.Printf("%s\n", auditTint(fmt.Sprintf("  %d. %s", i+1, f.Description), textPrimary))
	}
	fmt.Println()

	if missionDryRun {
		fmt.Println(auditTint("(dry-run: not executing workers)", textMuted))
		return nil
	}

	if missionVerify && missionFromTasks {
		pending := false
		for _, f := range m.Features {
			if f.Status != mission.FeatureCompleted {
				pending = true
				break
			}
		}
		if !pending {
			return fmt.Errorf("all tasks are already complete. No new implementation to verify")
		}
	}
	// Build system prompt for workers
	systemPrompt, err := buildSystemPrompt()
	if err != nil {
		return err
	}

	// Run features in parallel
	workerFn := mission.EngineWorker(effectiveProvider, effectiveModel, systemPrompt)
	if missionFromTasks {
		workerFn = graphTrackingWorker(board, workerFn)
	}

	var prog *CLIProgress
	if !IsQuiet() {
		prog = NewCLIProgress("Mission", []string{fmt.Sprintf("Executing %d features with %d workers", len(m.Features), cfg.MaxWorkers)})
		defer prog.Abort()
		prog.StartStep(0)
	}

	// Staged goal loop: PRD -> execute -> verify -> bounded fix rounds. The
	// engine gates each phase on the mission config, so runs without --prd
	// and --verify keep the legacy parallel-execution behavior.
	stagedOpts := []mission.StagedOption{}
	if missionFromTasks {
		stagedOpts = append(stagedOpts, mission.WithExecutionWaves(waves))
	}
	if missionPRD {
		generate := func(ctx context.Context, feature *mission.Feature) (string, error) {
			return prdWithLLM(ctx, feature, effectiveProvider, effectiveModel, settings)
		}
		stagedOpts = append(stagedOpts, mission.WithPRD(missionPRDFunc(generate)))
	}
	if missionVerify {
		validator := mission.ReadOnlyValidationWorker(effectiveProvider, effectiveModel, systemPrompt)
		stagedOpts = append(stagedOpts, mission.WithVerify(missionVerifyFunc(m, missionVerifyCommand, validator)), mission.WithCombinedVerification())
		if missionFixRounds > 0 {
			stagedOpts = append(stagedOpts, mission.WithFix(missionFixFunc(m, workerFn)))
		}
	}
	if err := m.BeginJournal(); err != nil {
		return fmt.Errorf("start mission recovery: %w", err)
	}
	runErr := m.RunStaged(ctx, workerFn, stagedOpts...)
	if board != nil && missionVerify {
		for _, f := range m.Features {
			if len(f.Attempts) == 0 {
				continue
			}
			board.Update(f.ID, func(task *tool.Task) {
				task.Status = tool.TaskStatusPending
				if runErr == nil && f.Status == mission.FeatureCompleted && f.VerificationResult != "" {
					task.Status = tool.TaskStatusCompleted
				}
			})
		}
	}
	defer func() {
		if summary := m.ReviewSummary(); summary != "" {
			fmt.Printf("\n%s", verifyloop.Redact(summary))
		}
		if attempts := m.AttemptSummary(); attempts != "" {
			fmt.Printf("\n%sReview with reflect mission lineage %s\n", verifyloop.Redact(attempts), m.ID)
			if m.HasRetainedCheckout() {
				fmt.Printf("Preview a draft with reflect mission recover %s --feature FEATURE_ID\n", m.ID)
			}
			if m.ReviewCommit() != "" {
				fmt.Printf("Inspect committed changes with reflect mission diff %s\n", m.ID)
			} else {
				fmt.Printf("Inspect a feature with reflect mission diff %s --feature FEATURE_ID\n", m.ID)
			}
		}
	}()
	if runErr != nil {
		if missionVerify {
			if ctx.Err() != nil {
				fmt.Println("Mission verdict: Interrupted")
			} else {
				fmt.Println("Mission verdict: Failed")
			}
		}
		if prog != nil {
			prog.FailStep(0, runErr.Error())
		}
		return runErr
	}
	if prog != nil {
		if m.Status == mission.StatusCompleted {
			prog.CompleteStep(0)
			prog.Done()
		} else {
			prog.FailStep(0, string(m.Status))
		}
	}

	if missionGasp {
		if err := m.ExportGASP(); err != nil {
			fmt.Printf("%s\n", auditTint(fmt.Sprintf("warning: GASP export failed: %v", err), textMuted))
		} else {
			fmt.Printf("GASP artifact: %s\n", filepath.Join(storage.StateDir(), "missions", m.ID, "mission.gasp.json"))
		}
	}

	// Print results
	fmt.Println()
	fmt.Println(auditTint(m.Summary(), textPrimary))
	fmt.Println()
	for _, f := range m.Features {
		status := icons.CheckBold() + " "
		statusColor := doneGreen
		if f.Status != mission.FeatureCompleted {
			status = icons.CloseThick() + " "
			statusColor = errorCoral
		}
		branch := f.Branch
		if n := len(f.Attempts); n > 0 {
			if commit := f.Attempts[n-1].CommitID; commit != "" {
				branch += " (" + commit[:min(7, len(commit))] + ")"
				if commit == m.Config.BaseBranch {
					branch += " · no new commit"
				}
			}
		} else {
			branch = "not dispatched"
		}
		fmt.Printf("  %s %s\n", auditTint(status, statusColor), auditTint(f.Description, textPrimary)+auditTint(" — "+branch, textMuted))
		if f.Status == mission.FeatureFailed && f.VerificationResult != "" {
			fmt.Printf("      %s\n", auditTint("verification: "+textutil.TruncateAppend(f.VerificationResult, 200), textMuted))
		}
		if f.Status == mission.FeatureBlocked && f.BlockedReason != "" {
			fmt.Printf("      %s\n", auditTint("blocked: "+textutil.TruncateAppend(f.BlockedReason, 200), statusColor))
		}
		if f.OverlapWarning != "" {
			fmt.Printf("      %s\n", auditTint("overlap: "+textutil.TruncateAppend(f.OverlapWarning, 200), warnAmber))
		}
	}
	if msgs := m.ReceiveParentMessages(); len(msgs) > 0 {
		fmt.Println()
		fmt.Println(auditTint("Family messages:", textPrimary))
		for _, msg := range msgs {
			fmt.Printf("  %s %s\n", auditTint("["+msg.From+"]", textMuted),
				auditTint(textutil.TruncateAppend(msg.Content, 200), textMuted))
		}
	}
	if missionFromTasks && len(m.WaveJoins) > 0 {
		fmt.Println()
		fmt.Println(auditTint("Wave joins:", textPrimary))
		for _, join := range m.WaveJoins {
			fmt.Printf("  %s\n", auditTint(fmt.Sprintf("%d. %s", join.Wave, join.Summary), textMuted))
		}
	}

	// Goal-loop verdict: map the post-verification mission status to an
	// explicit Completed/Partial/Failed result line. The failure-exit check
	// below then propagates Failed and Partial as a non-zero exit.
	if !missionVerify {
		fmt.Println("Mission verification disabled. Review the branches before merging.")
	}
	if missionVerify {
		verdict := missionVerdictText(m.Status)
		verdictColor := doneGreen
		switch m.Status {
		case mission.StatusFailed:
			verdictColor = errorCoral
		case mission.StatusPartial:
			verdictColor = warnAmber
		}
		fmt.Println()
		fmt.Printf("%s\n", auditTint("Mission verdict: "+verdict, verdictColor))
	}

	// Propagate feature failures as a non-zero exit so CI sees a real
	// failure instead of green: Mission.Run historically returned nil even
	// when every feature failed (H9), so `reflect mission` exited 0.
	// Pre-claim-blocked features count here too: they never dispatched and
	// need replanning, so a green exit would hide unfinished work.
	failed := 0
	for _, f := range m.Features {
		if f.Status != mission.FeatureCompleted {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("mission %s: %d/%d features failed/blocked", m.ID, failed, len(m.Features))
	}

	return nil
}

// missionPRDFunc adapts a PRD generator for the staged pipeline. The engine
// records the document on the feature; folding it into ExpectedBehavior is
// what makes the PRD phase actionable, because the implementation worker
// builds its prompt from those feature fields.
func missionPRDFunc(generate func(ctx context.Context, feature *mission.Feature) (string, error)) mission.PRDFunc {
	return func(ctx context.Context, feature *mission.Feature) (string, error) {
		prd, err := generate(ctx, feature)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(feature.ExpectedBehavior) == "" {
			feature.ExpectedBehavior = prd
		} else {
			feature.ExpectedBehavior = strings.TrimSpace(feature.ExpectedBehavior) + "\n\nPRD:\n" + prd
		}
		return prd, nil
	}
}

// missionVerifyFunc builds the staged pipeline's verification function. When
// a verify command is configured it runs against the feature's
// implementation in a detached checkout; otherwise the read-only validation
// worker's report decides: PASS marker(s) and no FAIL marker.
func missionVerifyFunc(m *mission.Mission, command string, validator mission.WorkerFunc) mission.VerifyFunc {
	return func(ctx context.Context, feature *mission.Feature, handoff *mission.Handoff) (bool, string, error) {
		if handoff == nil {
			// Nothing to verify (e.g. a task-graph feature that was already
			// complete before this run). Skip rather than fail the mission.
			return true, "skipped: no implementation handoff", nil
		}
		if strings.TrimSpace(command) != "" {
			return missionRunVerifyCommand(ctx, command, m.Config.RepoDir, feature, handoff)
		}
		// The implementation worker removes its clean worktree when
		// it returns, but the commit stays in the object store: point the
		// validator at the handed-off commit so it judges the change, not
		// the base branch.
		valCfg := m.Config
		if handoff.CommitID != "" {
			valCfg.BaseBranch = handoff.CommitID
		}
		report, err := validator(ctx, feature, m.Dir, valCfg)
		if err != nil {
			return false, "", err
		}
		if report == nil {
			return false, "", fmt.Errorf("validation worker returned no report for %s", feature.ID)
		}
		passed := missionVerdictPassed(report.Summary)
		result := verifyloop.Snippet(report.Summary, 1500)
		if !passed && !strings.Contains(result, "FAIL") {
			result = "FAIL: missing or conflicting verdict. " + result
		}
		return passed, result, nil
	}
}

// missionRunVerifyCommand runs the operator's verification command against
// one feature's pinned commit, falling back to a live checkout only for
// handoffs that have no commit.
func missionRunVerifyCommand(ctx context.Context, command, repoDir string, feature *mission.Feature, handoff *mission.Handoff) (bool, string, error) {
	dir := ""
	if handoff.CommitID == "" && handoff.RepoPath != "" {
		if stat, err := os.Stat(handoff.RepoPath); err == nil && stat.IsDir() {
			dir = handoff.RepoPath
		}
	}
	cleanup := func() {}
	if dir == "" && handoff.CommitID != "" {
		tmp, err := os.MkdirTemp("", "reflect-verify-")
		if err != nil {
			return false, "", err
		}
		// #nosec G204 -- fixed git executable; the commit comes from the worker handoff
		wt := exec.CommandContext(ctx, "git", "--no-replace-objects", "worktree", "add", "--detach", "--", tmp, handoff.CommitID)
		wt.Dir = repoDir
		if out, err := procgroup.CombinedOutput(wt); err != nil {
			_ = os.RemoveAll(tmp)
			return false, "", fmt.Errorf("checkout %s for verification: %w: %s", handoff.CommitID, err, verifyloop.Snippet(string(out), 500))
		}
		dir = tmp
		cleanup = func() {
			removeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			// #nosec G204 -- fixed git executable; tmp path is internal
			rm := exec.CommandContext(removeCtx, "git", "worktree", "remove", "--force", tmp)
			rm.Dir = repoDir
			_, _ = procgroup.CombinedOutput(rm)
		}
	}
	if dir == "" {
		return false, "", fmt.Errorf("feature %s has no worktree or commit to verify", feature.ID)
	}
	defer cleanup()

	check := verifyloop.RunCheck(ctx, dir, testrunner.Check{
		Kind: testrunner.KindTest, Command: workVerificationCommand(ctx, command).Args,
	}, 5*time.Minute, verifyloop.DefaultExec)
	if ctx.Err() != nil {
		return false, "", ctx.Err()
	}
	handoff.TestsPassed = check.Passed
	if check.Passed {
		return true, "verify command: PASS", nil
	}
	return false, fmt.Sprintf("verify command: FAIL (exit %d) %s\n%s", check.ExitCode, check.Error, verifyloop.Snippet(check.Output, 500)), nil
}

var (
	missionPass     = regexp.MustCompile("(?m)^(?:[ \\t*-]*|[^:\\n]*:[ \\t]*)PASS\\b")
	missionNegative = regexp.MustCompile("(?i)\\b(?:fail(?:ed|ure|ing|s)?|not\\s+pass|skip(?:ped)?|unknown|unverified)\\b")
)

// missionVerdictPassed interprets a read-only validation worker's report.
// The validator is instructed to give a concrete PASS or FAIL per acceptance
// criterion, so a report passes only when it carries at least one PASS
// marker and no FAIL marker; a report with neither is not a pass.
func missionVerdictPassed(report string) bool {
	return missionPass.MatchString(report) && !missionNegative.MatchString(report)
}

// missionFixFunc adapts the implementation worker into the staged
// pipeline's fix function. It folds the failed verification into the feature
// context (the worker prompt is built from those fields) and continues from
// the handed-off commit so the fix lands on top of the previous attempt
// instead of the base branch.
func missionFixFunc(m *mission.Mission, workerFn mission.WorkerFunc) mission.FixFunc {
	return func(ctx context.Context, feature *mission.Feature, verificationResult string, handoff *mission.Handoff) (*mission.Handoff, error) {
		feature.Branch = fmt.Sprintf("reflect-mission/%s/%s/fix-%d", m.ID, feature.ID, feature.FixAttempts+1)
		if handoff == nil {
			return workerFn(ctx, feature, m.Dir, m.Config)
		}
		origBehavior := feature.ExpectedBehavior
		feature.ExpectedBehavior = strings.TrimSpace(origBehavior) + "\n\nThe previous attempt failed verification:\n" + verificationResult
		defer func() { feature.ExpectedBehavior = origBehavior }()
		fixCfg := m.Config
		if handoff.CommitID != "" {
			fixCfg.ReviewBase = m.Config.BaseBranch
			if len(feature.Attempts) > 0 {
				fixCfg.ReviewBase = feature.Attempts[0].Base
			}
			fixCfg.BaseBranch = handoff.CommitID
		}
		return workerFn(ctx, feature, m.Dir, fixCfg)
	}
}

// missionVerdictText maps the mission status after the staged pipeline to
// the operator-facing goal-loop verdict.
func missionVerdictText(status mission.Status) string {
	switch status {
	case mission.StatusFailed:
		return "Failed"
	case mission.StatusPartial:
		return "Partial"
	default:
		return "Completed"
	}
}

// applyUsageLimitsToMissionConfig maps usage_limits settings onto a
// mission Config (P1-11/G17): per-worker steps/tokens are applied to each
// worker session in newWorkerSession, and wall-clock reuses the existing
// PerWorkerTimeout context bound. The project/agent quota axes and the
// quota window map alongside the hard axes; workers charge them to the
// canonical project key derived from Config.RepoDir by the multiagent
// layer (not stamped here), so project spend accrues to the source repo
// instead of fragmenting across ephemeral worktrees. A window alone
// enables nothing. Unset section leaves the zero config.
func applyUsageLimitsToMissionConfig(cfg *mission.Config, settings reflectconfig.Settings) {
	if u := settings.UsageLimits; u != nil {
		cfg.PerWorkerMaxSteps = u.EffectiveMaxSteps()
		cfg.PerWorkerTokenBudget = u.TokenBudget
		if u.WallClockSeconds > 0 {
			cfg.PerWorkerTimeout = time.Duration(u.WallClockSeconds) * time.Second
		}
		cfg.PerWorkerProjectTokenQuota = u.ProjectTokenQuota
		cfg.PerWorkerProjectCostQuotaUSD = u.ProjectCostQuotaUSD
		cfg.PerWorkerAgentTokenQuota = u.AgentTokenQuota
		cfg.PerWorkerAgentCostQuotaUSD = u.AgentCostQuotaUSD
		if u.QuotaWindowSeconds > 0 {
			cfg.PerWorkerQuotaWindow = time.Duration(u.QuotaWindowSeconds) * time.Second
		}
	}
}

// missionSessionFactory intersects the role's allowlist with the invocation's
// profile. Each validator receives only its permitted read-only capabilities.
func missionSessionFactory(settings reflectconfig.Settings, p profile.Plan) mission.WorkerSessionFactory {
	return func(ctx context.Context, provider, model, prompt string, allowed []tool.Tool) (*engine.Session, error) {
		registry := tool.NewRegistry()
		for _, candidate := range allowed {
			if (nativeToolPlugin{tool: candidate}).enabled(p) {
				if err := registry.Register(candidate); err != nil {
					return nil, err
				}
			}
		}
		var sess *engine.Session
		if p.Choice("model") == "model.relay" {
			selection := reflectconfig.EffectiveSelectionWithSettings(ctx, settings, reflectconfig.SelectionOptions{ProviderOverride: provider, ModelOverride: model})
			sess = engine.NewReflectSessionForSettings(ctx, settings, selection, provider, model, prompt, registry)
		} else {
			sess = engine.NewSessionWithClient(nil, provider, model, prompt, registry, false)
		}
		if err := applySessionHarness(sess, p); err != nil {
			return nil, err
		}
		return sess, nil
	}
}

func planWithLLM(ctx context.Context, prompt, provider, model string, settings reflectconfig.Settings) ([]mission.Feature, error) {
	planPrompt := fmt.Sprintf(
		"Decompose this task into independent features that can be implemented in parallel.\n\n"+
			"Task: %s\n\n"+
			"Return ONLY a JSON array of objects, each with a\\\"description\\\" string (and optional\\n"+
			"\\\"expected_behavior\\\" string and optional \\\"declared_paths\\\" array of repo-relative\\n"+
			"paths or globs the feature expects to touch — used to pre-claim paths before workers\\n"+
			"run, so features declaring overlapping paths are blocked and replanned instead of\\n"+
			"colliding at merge). Each feature must be:\n"+
			"- Independent (can be implemented without the others)\n"+
			"- Specific (clear what to implement)\n"+
			"- Testable (has clear success criteria)\n\n"+
			"Do not include any text outside the JSON array.",
		prompt,
	)

	registry := tool.NewRegistry()
	sess, err := newConfiguredReflectSession(settings, provider, model, planPrompt, registry, logger.New(io.Discard, logger.Error))
	if err != nil {
		return nil, err
	}
	_ = sess.SetMaxTurns(1)
	defer sess.Close()
	sess.SetPermissionFn(nil)
	sess.AddUser(planPrompt)
	events, err := sess.Stream(ctx)
	if err != nil {
		return nil, err
	}

	text, err := collectPlanning(events)
	if err != nil {
		return nil, err
	}
	return parseFeatures(text), nil
}

// prdWithLLM generates a product requirements document for one feature via a
// single-turn LLM call, mirroring planWithLLM's session setup.
func prdWithLLM(ctx context.Context, feature *mission.Feature, provider, model string, settings reflectconfig.Settings) (string, error) {
	prdPrompt := fmt.Sprintf(
		"Write a concise product requirements document for one feature of a larger mission.\n\n"+
			"Feature: %s\nDescription: %s\nExpected behavior: %s\n\n"+
			"Cover the goal, acceptance criteria (each independently checkable), and constraints. "+
			"Keep it under 300 words. Do not include any text outside the document.",
		feature.ID, feature.Description, feature.ExpectedBehavior,
	)

	registry := tool.NewRegistry()
	sess, err := newConfiguredReflectSession(settings, provider, model, prdPrompt, registry, logger.New(io.Discard, logger.Error))
	if err != nil {
		return "", err
	}
	_ = sess.SetMaxTurns(1)
	defer sess.Close()
	sess.SetPermissionFn(nil)
	sess.AddUser(prdPrompt)
	events, err := sess.Stream(ctx)
	if err != nil {
		return "", err
	}

	text, err := collectPlanning(events)
	return strings.TrimSpace(text), err
}

// collectPlanning returns the text of a single planning turn. A failed or
// cut-off answer is an error: half a feature list still parses as features.
func collectPlanning(events <-chan engine.StreamEvent) (string, error) {
	var text strings.Builder
	var failed error
	var finished bool
	for ev := range events {
		switch {
		case ev.Type == "content":
			text.WriteString(ev.Content)
		case ev.Type == "tool_use":
			failed = errors.New("planning cannot invoke tools")
		case ev.Type == "error":
			failed = errors.New(ev.Content)
		case ev.Type == "done":
			finished = true
			if failed == nil && ev.StopReason != engine.StopTurnLimit {
				failed = ev.Incomplete()
			}
		}
	}
	if failed == nil && !finished {
		failed = errors.New("planner stopped before completing its response")
	}
	return text.String(), failed
}

func parseFeatures(text string) []mission.Feature {
	text = strings.TrimSpace(text)
	// Prefer structured JSON when the model emits it. This keeps descriptions
	// (and optional metadata) out of fragile line parsing and avoids dropped
	// features when a description contains newlines.
	if strings.HasPrefix(text, "[") {
		var parsed []struct {
			Description      string   `json:"description"`
			ExpectedBehavior string   `json:"expected_behavior,omitempty"`
			OutputSchema     string   `json:"output_schema,omitempty"`
			DeclaredPaths    []string `json:"declared_paths,omitempty"`
		}
		if err := json.Unmarshal([]byte(text), &parsed); err == nil && len(parsed) > 0 {
			var features []mission.Feature
			for _, p := range parsed {
				if strings.TrimSpace(p.Description) == "" {
					continue
				}
				features = append(features, mission.Feature{
					Description:      p.Description,
					ExpectedBehavior: p.ExpectedBehavior,
					OutputSchema:     p.OutputSchema,
					DeclaredPaths:    p.DeclaredPaths,
				})
			}
			if len(features) > 0 {
				return features
			}
		}
	}

	var features []mission.Feature
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Strip numbering: "1. ", "1) ", "- "
		for _, prefix := range []string{"- ", "* "} {
			line = strings.TrimPrefix(line, prefix)
		}
		if len(line) > 2 && line[0] >= '0' && line[0] <= '9' {
			idx := strings.IndexAny(line, ".)")
			if idx > 0 && idx < 4 {
				line = strings.TrimSpace(line[idx+1:])
			}
		}
		if line == "" {
			continue
		}
		features = append(features, mission.Feature{
			Description: line,
		})
	}
	return features
}

func getCurrentBranch(dir string) string {
	cmd := exec.CommandContext(context.Background(), "git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "main"
	}
	return strings.TrimSpace(string(out))
}
