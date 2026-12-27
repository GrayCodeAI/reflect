package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/GrayCodeAI/reflect/internal/testrunner"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

const (
	defaultSpecLoopRetries = 2
	defaultVerifyTimeout   = 5 * time.Minute
	maxFailureSnippetChars = 2000
)

// SpecLoopConfig configures a fresh-context Ralph spec loop that executes
// unchecked tasks from .reflect/specs/<slug>/tasks.md one slice per Session.
type SpecLoopConfig struct {
	Slug string
	// RepoDir is the workspace root containing .reflect/specs/<slug>.
	// Defaults to base.WorkingDir() or os.Getwd().
	RepoDir string
	// MaxTasks limits how many unchecked tasks are completed in this run (<= 0 = all).
	MaxTasks int
	// MaxRetriesPerTask controls retries after failed verification.
	// 0 defaults to 2 retries (3 attempts total); negative disables retries (1 attempt).
	MaxRetriesPerTask int
	// VerifyCmd runs an explicit shell command via `sh -c` after each slice.
	// When empty and VerifyFn is nil, testrunner.Detect(repoDir) checks are executed.
	VerifyCmd string
	// VerifyFn overrides shell/testrunner verification when non-nil (useful for tests).
	VerifyFn func(ctx context.Context, task spec.Task, repoDir string) (passed bool, detail string, err error)
	// Parallel fans out independent [P] / disjoint-file tasks from tasks.md
	// into isolated git worktrees concurrently, then merges verified slices back.
	Parallel bool
	// BestOf competes multiple isolated candidate worktrees per slice (<=5) and
	// merges the smallest verified passing patch when > 1 on clean git repos.
	BestOf int
	// Sandbox optionally configures OS/container sandbox isolation for slice
	// sub-sessions ("", "off", "auto", "os", "docker", etc.).
	Sandbox string
	// SessionFactory overrides default fresh subSession creation when non-nil.
	SessionFactory func(task spec.Task, attempt int) (*Session, error)
	// OnProgress receives live lifecycle updates for each slice attempt and check.
	OnProgress func(SpecLoopProgress)
}

// SpecLoopProgress reports incremental Ralph loop events to TUI/CLI callers.
type SpecLoopProgress struct {
	Task        spec.Task
	Attempt     int
	MaxAttempts int
	Phase       string // "start", "agent_done", "verify_pass", "verify_fail", "task_done", "stopped"
	Detail      string
}

// SpecLoopStep summarizes the outcome of a single task processed by RunSpecLoop.
type SpecLoopStep struct {
	Task         spec.Task
	Attempts     int
	Verified     bool
	VerifyDetail string
	AgentOutput  string
	WorktreePath string
	Branch       string
	Err          string
}

// SpecLoopResult summarizes an entire Ralph spec loop execution.
type SpecLoopResult struct {
	Slug           string
	CompletedCount int
	FailedCount    int
	RemainingCount int
	StoppedReason  string // "all_tasks_complete", "max_tasks_reached", "verify_failed", "agent_error", "context_canceled", "no_tasks"
	Steps          []SpecLoopStep
}

// RunSpecLoop executes unchecked tasks in tasks.md sequentially, creating a
// brand-new Session context for every task attempt, running hard verification
// backpressure before marking `- [x]`, and retrying with failure context up to
// MaxRetriesPerTask.
func RunSpecLoop(ctx context.Context, base *Session, cfg SpecLoopConfig) (SpecLoopResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	repoDir, err := resolveSpecLoopRepoDir(base, cfg.RepoDir)
	if err != nil {
		return SpecLoopResult{}, err
	}
	// Discovered checks inside temporary worktrees share the original
	// project's trust decision. Never trust a temporary parent directory.
	cfg.RepoDir = repoDir

	slug, err := resolveSpecLoopSlug(base, repoDir, cfg.Slug)
	if err != nil {
		return SpecLoopResult{}, err
	}
	if slug == "" {
		return SpecLoopResult{}, fmt.Errorf("no active spec found with tasks.md under %s", filepath.Join(repoDir, ".reflect", "specs"))
	}

	specDir, err := spec.SpecDirInRepo(repoDir, slug)
	if err != nil {
		return SpecLoopResult{}, err
	}
	tasksPath := filepath.Join(specDir, "tasks.md")

	res := SpecLoopResult{Slug: slug}
	maxAttempts := resolveSpecLoopMaxAttempts(cfg.MaxRetriesPerTask)
	emit := func(ev SpecLoopProgress) {
		if cfg.OnProgress != nil {
			cfg.OnProgress(ev)
		}
	}

	initialTasks, err := loadSpecTasksFile(tasksPath)
	if err != nil {
		return res, err
	}
	if len(initialTasks) == 0 {
		res.StoppedReason = "no_tasks"
		emit(SpecLoopProgress{Phase: "stopped", Detail: "No tasks found in tasks.md"})
		return res, nil
	}
	if cfg.Parallel {
		return runParallelSpecLoop(ctx, base, cfg, repoDir, specDir, tasksPath, slug, maxAttempts, emit)
	}

	for {
		if err := ctx.Err(); err != nil {
			res.StoppedReason = "context_canceled"
			res.RemainingCount = countRemainingTasks(tasksPath)
			emit(SpecLoopProgress{Phase: "stopped", Detail: err.Error()})
			return res, err
		}

		tasks, err := loadSpecTasksFile(tasksPath)
		if err != nil {
			return res, err
		}
		nextTask, remaining, ok := firstUncheckedTask(tasks)
		res.RemainingCount = remaining
		if !ok {
			res.StoppedReason = "all_tasks_complete"
			emit(SpecLoopProgress{Phase: "stopped", Detail: "All tasks in tasks.md are complete"})
			return res, nil
		}
		if cfg.MaxTasks > 0 && res.CompletedCount >= cfg.MaxTasks {
			res.StoppedReason = "max_tasks_reached"
			emit(SpecLoopProgress{Phase: "stopped", Detail: fmt.Sprintf("Reached max tasks limit (%d)", cfg.MaxTasks)})
			return res, nil
		}

		step := runSingleSpecTask(ctx, base, cfg, repoDir, specDir, tasksPath, slug, nextTask, maxAttempts, emit)
		res.Steps = append(res.Steps, step)
		if step.Verified {
			res.CompletedCount++
			res.RemainingCount = countRemainingTasks(tasksPath)
			continue
		}

		res.FailedCount++
		res.RemainingCount = countRemainingTasks(tasksPath)
		switch {
		case ctx.Err() != nil:
			res.StoppedReason = "context_canceled"
			emit(SpecLoopProgress{Task: nextTask, Phase: "stopped", Detail: ctx.Err().Error()})
			return res, ctx.Err()
		case step.Err != "" && step.VerifyDetail == "":
			res.StoppedReason = "agent_error"
		default:
			res.StoppedReason = "verify_failed"
		}
		emit(SpecLoopProgress{Task: nextTask, Phase: "stopped", Detail: res.StoppedReason})
		return res, nil
	}
}

func runSingleSpecTask(
	ctx context.Context,
	base *Session,
	cfg SpecLoopConfig,
	repoDir, specDir, tasksPath, slug string,
	task spec.Task,
	maxAttempts int,
	emit func(SpecLoopProgress),
) SpecLoopStep {
	return runSingleSpecTaskInDir(ctx, base, cfg, repoDir, specDir, tasksPath, slug, task, maxAttempts, true, emit)
}

func runSingleSpecTaskInDir(
	ctx context.Context,
	base *Session,
	cfg SpecLoopConfig,
	workDir, specDir, tasksPath, slug string,
	task spec.Task,
	maxAttempts int,
	markComplete bool,
	emit func(SpecLoopProgress),
) SpecLoopStep {
	if cfg.BestOf > 1 && markComplete {
		// A failed isolated run must never retry directly in the user's checkout.
		return runBestOfNSpecTask(ctx, base, cfg, workDir, specDir, tasksPath, slug, task, emit)
	}
	step := SpecLoopStep{Task: task}
	var lastFailure string

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			step.Err = err.Error()
			return step
		}
		step.Attempts = attempt
		emit(SpecLoopProgress{
			Task:        task,
			Attempt:     attempt,
			MaxAttempts: maxAttempts,
			Phase:       "start",
			Detail:      task.Description,
		})

		sub, err := newFreshSpecSliceSession(base, workDir, slug, cfg, task, attempt)
		if err != nil {
			step.Err = err.Error()
			lastFailure = err.Error()
			emit(SpecLoopProgress{Task: task, Attempt: attempt, MaxAttempts: maxAttempts, Phase: "verify_fail", Detail: step.Err})
			continue
		}

		prompt := buildSpecSlicePrompt(workDir, specDir, slug, task, attempt, maxAttempts, lastFailure)
		agentOut, agentErr := executeFreshSpecSlice(ctx, sub, prompt)
		step.AgentOutput = agentOut
		emit(SpecLoopProgress{
			Task:        task,
			Attempt:     attempt,
			MaxAttempts: maxAttempts,
			Phase:       "agent_done",
			Detail:      task.Description,
		})

		if agentErr != nil {
			step.Err = agentErr.Error()
			step.VerifyDetail = ""
			lastFailure = fmt.Sprintf("Previous slice attempt ended with agent error: %v", agentErr)
			if ctx.Err() != nil {
				return step
			}
			emit(SpecLoopProgress{Task: task, Attempt: attempt, MaxAttempts: maxAttempts, Phase: "verify_fail", Detail: lastFailure})
			continue
		}
		step.Err = ""

		passed, detail, verifyErr := runSpecSliceVerify(ctx, cfg, task, workDir)
		step.VerifyDetail = detail
		if verifyErr != nil && detail == "" {
			step.VerifyDetail = verifyErr.Error()
		}
		if passed && verifyErr == nil {
			emit(SpecLoopProgress{Task: task, Attempt: attempt, MaxAttempts: maxAttempts, Phase: "verify_pass", Detail: detail})
			if markComplete {
				if err := ctx.Err(); err != nil {
					step.Err = err.Error()
					return step
				}
				if markErr := spec.MarkTaskCompleted(tasksPath, task); markErr != nil {
					step.Err = markErr.Error()
					return step
				}
				emit(SpecLoopProgress{Task: task, Attempt: attempt, MaxAttempts: maxAttempts, Phase: "task_done", Detail: task.Description})
			}
			step.Verified = true
			return step
		}

		if detail != "" {
			lastFailure = detail
		} else if verifyErr != nil {
			lastFailure = verifyErr.Error()
		} else {
			lastFailure = "verification failed without details"
		}
		emit(SpecLoopProgress{Task: task, Attempt: attempt, MaxAttempts: maxAttempts, Phase: "verify_fail", Detail: lastFailure})
	}
	return step
}

func newFreshSpecSliceSession(
	base *Session,
	repoDir, slug string,
	cfg SpecLoopConfig,
	task spec.Task,
	attempt int,
) (*Session, error) {
	var (
		sub *Session
		err error
	)
	if cfg.SessionFactory != nil {
		sub, err = cfg.SessionFactory(task, attempt)
		if err != nil {
			return nil, fmt.Errorf("create spec slice session: %w", err)
		}
		if sub == nil {
			return nil, fmt.Errorf("SessionFactory returned nil session")
		}
	} else {
		if base == nil {
			return nil, fmt.Errorf("base session is nil and no SessionFactory configured")
		}
		var reg *tool.Registry
		if base.Tools() != nil {
			reg = base.Tools().Registry()
		}
		var basePrompt string
		if base.Persistence() != nil {
			basePrompt = base.Persistence().System()
		}
		sub, err = base.subSession(base.Model(), basePrompt, reg, ChildPersona{
			Preset: fmt.Sprintf("spec-%s", slug),
		})
		if err != nil {
			return nil, fmt.Errorf("create fresh sub-session: %w", err)
		}
	}

	sub.SetWorkingDir(repoDir)
	if sub.PermSvc() != nil {
		if base != nil && base.PermSvc() != nil {
			if base.PermSvc().PermissionFn() != nil {
				sub.PermSvc().SetPermissionFn(base.PermSvc().PermissionFn())
			}
			if base.PermSvc().AskUserFn() != nil {
				sub.PermSvc().SetAskUserFn(base.PermSvc().AskUserFn())
			}
			sub.PermSvc().ApplyPolicySnapshot(base.PermSvc().PolicySnapshot())
			if seam, allowDangerous, _, enabled := base.PermSvc().ClassifierAutoConfig(); enabled && seam != nil {
				sub.PermSvc().ConfigureClassifierAuto(seam, allowDangerous, true)
			}
			if base.perms != nil {
				sub.PermSvc().SetExtChain(base.perms.extChain)
			}
		}
		sub.PermSvc().SetSpecSlug(slug)
		sub.PermSvc().SetSpecStage(safety.SpecStageImplementing)
		sub.PermSvc().SetSpecAllowTests(true)
	}
	_ = sub.SetWorkMode(WorkModeAct)
	if err := configureChildSandbox(base, sub, cfg.Sandbox); err != nil {
		return nil, err
	}
	return sub, nil
}

func executeFreshSpecSlice(ctx context.Context, sub *Session, prompt string) (string, error) {
	sub.AddUser(prompt)
	ch, err := sub.Stream(ctx)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	var errMsg string
	for ev := range ch {
		switch ev.Type {
		case "content":
			out.WriteString(ev.Content)
		case "error":
			if errMsg == "" {
				errMsg = ev.Content
			}
		case "done":
			if err := ev.Incomplete(); err != nil && errMsg == "" {
				errMsg = err.Error()
			}
		}
	}
	if errMsg != "" {
		return out.String(), fmt.Errorf("%s", errMsg)
	}
	return out.String(), nil
}

func runBestOfNSpecTask(
	ctx context.Context,
	base *Session,
	cfg SpecLoopConfig,
	workDir, specDir, tasksPath, slug string,
	task spec.Task,
	emit func(SpecLoopProgress),
) SpecLoopStep {
	step := SpecLoopStep{Task: task, Attempts: 1}
	emit(SpecLoopProgress{
		Task:        task,
		Attempt:     1,
		MaxAttempts: 1,
		Phase:       "start",
		Detail:      fmt.Sprintf("%s (best-of-%d)", task.Description, min(cfg.BestOf, maxBestOfN)),
	})
	prompt := buildSpecSlicePrompt(workDir, specDir, slug, task, 1, 1, "")
	bonRes, err := RunBestOfN(ctx, base, BestOfNConfig{
		RepoDir:     workDir,
		Prompt:      prompt,
		N:           cfg.BestOf,
		VerifyCmd:   cfg.VerifyCmd,
		Sandbox:     cfg.Sandbox,
		ApplyWinner: true,
		VerifyFn: func(vCtx context.Context, wt string) (bool, string, error) {
			return runSpecSliceVerify(vCtx, cfg, task, wt)
		},
		CandidateRunner: func(cCtx context.Context, idx int, wt string) (string, error) {
			sub, sErr := newFreshSpecSliceSession(base, wt, slug, cfg, task, idx+1)
			if sErr != nil {
				return "", sErr
			}
			cPrompt := buildSpecSlicePrompt(wt, specDir, slug, task, idx+1, cfg.BestOf, "")
			return executeFreshSpecSlice(cCtx, sub, cPrompt)
		},
	})
	if bonRes.HasWinner {
		win := bonRes.Candidates[bonRes.WinnerIdx]
		step.AgentOutput = win.Output
		step.VerifyDetail = win.VerifyDetail
		if err != nil {
			step.Branch, step.WorktreePath = win.Branch, win.WorktreePath
		}
	}
	if err != nil || !bonRes.HasWinner {
		if err != nil {
			step.Err = verifyloop.Redact(err.Error())
		} else {
			failure := withCandidatePaths(fmt.Errorf("no candidate passed verification"), bonRes.Candidates)
			step.Err = verifyloop.Redact(failure.Error())
		}
		step.VerifyDetail = step.Err
		emit(SpecLoopProgress{Task: task, Attempt: 1, MaxAttempts: 1, Phase: "verify_fail", Detail: step.Err})
		return step
	}
	emit(SpecLoopProgress{Task: task, Attempt: 1, MaxAttempts: 1, Phase: "verify_pass", Detail: step.VerifyDetail})
	if ctx.Err() != nil {
		step.Err = ctx.Err().Error()
		return step
	}
	step.Verified = true
	if markErr := spec.MarkTaskCompleted(tasksPath, task); markErr != nil {
		step.Err = markErr.Error()
		step.Verified = false
		return step
	}
	emit(SpecLoopProgress{Task: task, Attempt: 1, MaxAttempts: 1, Phase: "task_done", Detail: task.Description})
	return step
}

func runSpecSliceVerify(ctx context.Context, cfg SpecLoopConfig, task spec.Task, repoDir string) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if cfg.VerifyFn != nil {
		passed, detail, err := cfg.VerifyFn(ctx, task, repoDir)
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		return passed, detail, err
	}

	vctx, cancel := context.WithTimeout(ctx, defaultVerifyTimeout)
	defer cancel()

	if cmdStr := strings.TrimSpace(cfg.VerifyCmd); cmdStr != "" {
		return runVerifyShellCommand(vctx, repoDir, cmdStr)
	}

	checks, err := testrunner.Detect(repoDir)
	if err != nil {
		return false, "", fmt.Errorf("detect verification checks: %w", err)
	}
	if len(checks) == 0 {
		return false, "no automated checks detected. Specify a verification command before completing the task", nil
	}
	source := cfg.RepoDir
	if source == "" {
		source = repoDir
	}
	if ProjectTrust(source).Blocked {
		return false, fmt.Sprintf("project checks require trust. Review the workspace before using reflect trust add %q", source), nil
	}

	var details []string
	for _, check := range checks {
		result := verifyloop.RunCheck(vctx, repoDir, check, defaultVerifyTimeout, verifyloop.DefaultExec)
		if err := vctx.Err(); err != nil {
			return false, "", err
		}
		if !result.Passed {
			msg := fmt.Sprintf("check %s (%s) failed (exit %d)", check.Name, result.Command, result.ExitCode)
			if result.Error != "" {
				msg += ": " + result.Error
			}
			return false, msg + "\n" + tailSnippet(result.Output, maxFailureSnippetChars), nil
		}
		if summary := result.Summary; summary != nil && summary.Total > 0 {
			details = append(details, fmt.Sprintf("%s (%d/%d passed)", check.Name, summary.Passed, summary.Total))
		} else {
			details = append(details, fmt.Sprintf("%s (ok)", check.Name))
		}
	}
	return true, strings.Join(details, "; "), nil
}

func runVerifyShellCommand(ctx context.Context, repoDir, command string) (bool, string, error) {
	// The operator supplied a shell command explicitly. Keep it and any
	// credentials in its arguments out of progress messages and repair prompts.
	out, code, err := verifyloop.DefaultExec(ctx, repoDir, []string{"sh", "-c", command})
	if ctx.Err() != nil {
		return false, "", ctx.Err()
	}
	if err != nil {
		return false, "", fmt.Errorf("run verification command: %w", err)
	}
	out = verifyloop.Redact(strings.TrimSpace(out))
	check := testrunner.Check{Kind: testrunner.KindTest}
	failure := testrunner.TestFailure(check, out, testrunner.ParseSummary(check, out, ""))
	if code != 0 || failure != "" {
		msg := fmt.Sprintf("verification command failed (exit %d)", code)
		if failure != "" {
			msg += ": " + failure
		}
		if out != "" {
			msg += "\n" + tailSnippet(out, maxFailureSnippetChars)
		}
		return false, msg, nil
	}
	if out == "" {
		return true, "verification command passed", nil
	}
	return true, tailSnippet(out, maxFailureSnippetChars), nil
}

func buildSpecSlicePrompt(repoDir, specDir, slug string, task spec.Task, attempt, maxAttempts int, lastFailure string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are running an isolated fresh-context Ralph loop iteration (attempt %d/%d) for spec `%s` in `%s`.\n\n", attempt, maxAttempts, slug, repoDir)
	b.WriteString("## Target Slice (Implement ONLY This Task)\n")
	if task.Phase != "" {
		fmt.Fprintf(&b, "- Phase: %s\n", task.Phase)
	}
	if task.Number != "" {
		fmt.Fprintf(&b, "- Task %s: %s\n", task.Number, task.Description)
	} else {
		fmt.Fprintf(&b, "- Task: %s\n", task.Description)
	}
	if len(task.Files) > 0 {
		fmt.Fprintf(&b, "- Target files: %s\n", strings.Join(task.Files, ", "))
	}
	if len(task.ReqIDs) > 0 {
		fmt.Fprintf(&b, "- Requirement IDs: %s\n", strings.Join(task.ReqIDs, ", "))
	}

	b.WriteString("\n## Durable Spec Context Files\n")
	for _, name := range []string{"proposal.md", "interview.md", "spec.md", "design.md", "plan.md", "tasks.md", "learnings.md"} {
		full := filepath.Join(specDir, name)
		if info, err := os.Stat(full); err == nil && !info.IsDir() {
			fmt.Fprintf(&b, "- %s\n", full)
		}
	}
	mockupsDir := filepath.Join(specDir, "mockups")
	if entries, err := os.ReadDir(mockupsDir); err == nil {
		var files []string
		for _, e := range entries {
			if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				files = append(files, filepath.Join(mockupsDir, e.Name()))
			}
		}
		if len(files) > 0 {
			fmt.Fprintf(&b, "- Interactive mockups: %s\n", strings.Join(files, ", "))
		}
	}

	if strings.TrimSpace(lastFailure) != "" {
		b.WriteString("\n## Previous Attempt Failure (Fix This Before Finishing)\n")
		b.WriteString(tailSnippet(strings.TrimSpace(lastFailure), maxFailureSnippetChars))
		b.WriteString("\n")
	}

	b.WriteString("\n## Rules\n")
	b.WriteString("1. Read the spec/design/tasks/learnings files you need for this slice.\n")
	b.WriteString("2. Implement only this single slice cleanly, plus focused tests for it.\n")
	b.WriteString("3. Run focused checks before stopping. Do NOT mark other tasks complete; the harness updates tasks.md after hard verification passes.\n")
	return b.String()
}

func resolveSpecLoopRepoDir(base *Session, explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return "", fmt.Errorf("resolve repo dir: %w", err)
		}
		return abs, nil
	}
	if base != nil {
		if wd := strings.TrimSpace(base.WorkingDir()); wd != "" {
			return wd, nil
		}
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}
	return wd, nil
}

func resolveSpecLoopSlug(base *Session, repoDir, explicit string) (string, error) {
	if s := strings.TrimSpace(explicit); s != "" {
		return s, nil
	}
	if base != nil && base.PermSvc() != nil {
		if s := strings.TrimSpace(base.PermSvc().SpecSlug()); s != "" {
			return s, nil
		}
	}
	return spec.LatestSpecWithTasks(repoDir)
}

func resolveSpecLoopMaxAttempts(maxRetries int) int {
	switch {
	case maxRetries < 0:
		return 1
	case maxRetries == 0:
		return defaultSpecLoopRetries + 1
	default:
		return maxRetries + 1
	}
}

func loadSpecTasksFile(path string) ([]spec.Task, error) {
	data, err := os.ReadFile(filepath.Clean(path)) // #nosec G304 -- validated spec tasks.md path
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return spec.ParseTasks(string(data)), nil
}

func firstUncheckedTask(tasks []spec.Task) (spec.Task, int, bool) {
	var (
		next      spec.Task
		found     bool
		remaining int
	)
	for _, t := range tasks {
		if !t.Completed {
			remaining++
			if !found {
				next = t
				found = true
			}
		}
	}
	return next, remaining, found
}

func countRemainingTasks(path string) int {
	tasks, err := loadSpecTasksFile(path)
	if err != nil {
		return 0
	}
	_, remaining, _ := firstUncheckedTask(tasks)
	return remaining
}

func tailSnippet(s string, maxChars int) string {
	if maxChars <= 0 || len(s) <= maxChars {
		return s
	}
	return "...(truncated)\n" + s[len(s)-maxChars:]
}
