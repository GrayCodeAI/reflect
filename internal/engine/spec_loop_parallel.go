package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/spec"
)

const maxParallelSpecWorkers = 4

func runParallelSpecLoop(
	ctx context.Context,
	base *Session,
	cfg SpecLoopConfig,
	repoDir, specDir, tasksPath, slug string,
	maxAttempts int,
	emit func(SpecLoopProgress),
) (SpecLoopResult, error) {
	res := SpecLoopResult{Slug: slug}
	var emitMu sync.Mutex
	safeEmit := func(ev SpecLoopProgress) {
		if emit == nil {
			return
		}
		emitMu.Lock()
		defer emitMu.Unlock()
		emit(ev)
	}

	for {
		if err := ctx.Err(); err != nil {
			res.StoppedReason = "context_canceled"
			res.RemainingCount = countRemainingTasks(tasksPath)
			safeEmit(SpecLoopProgress{Phase: "stopped", Detail: err.Error()})
			return res, err
		}

		tasks, err := loadSpecTasksFile(tasksPath)
		if err != nil {
			return res, err
		}
		var unchecked []spec.Task
		for _, t := range tasks {
			if !t.Completed {
				unchecked = append(unchecked, t)
			}
		}
		res.RemainingCount = len(unchecked)
		if len(unchecked) == 0 {
			res.StoppedReason = "all_tasks_complete"
			safeEmit(SpecLoopProgress{Phase: "stopped", Detail: "All tasks in tasks.md are complete"})
			return res, nil
		}
		if cfg.MaxTasks > 0 && res.CompletedCount >= cfg.MaxTasks {
			res.StoppedReason = "max_tasks_reached"
			safeEmit(SpecLoopProgress{Phase: "stopped", Detail: fmt.Sprintf("Reached max tasks limit (%d)", cfg.MaxTasks)})
			return res, nil
		}

		groups := spec.AnalyzeTaskGroups(unchecked)
		group := groups[0]
		batch := append([]spec.Task(nil), group.Tasks...)
		if cfg.MaxTasks > 0 {
			budget := cfg.MaxTasks - res.CompletedCount
			if budget < len(batch) {
				batch = batch[:budget]
			}
		}

		if !group.Parallel || len(batch) <= 1 || !canRunParallelGitWorktrees(ctx, repoDir) {
			for _, task := range batch {
				if cfg.MaxTasks > 0 && res.CompletedCount >= cfg.MaxTasks {
					res.StoppedReason = "max_tasks_reached"
					safeEmit(SpecLoopProgress{Phase: "stopped", Detail: fmt.Sprintf("Reached max tasks limit (%d)", cfg.MaxTasks)})
					return res, nil
				}
				step := runSingleSpecTaskInDir(ctx, base, cfg, repoDir, specDir, tasksPath, slug, task, maxAttempts, true, safeEmit)
				res.Steps = append(res.Steps, step)
				if step.Verified {
					res.CompletedCount++
					res.RemainingCount = countRemainingTasks(tasksPath)
					continue
				}
				res.FailedCount++
				res.RemainingCount = countRemainingTasks(tasksPath)
				res.StoppedReason = failureStopReason(ctx, step)
				safeEmit(SpecLoopProgress{Task: task, Phase: "stopped", Detail: res.StoppedReason})
				if ctx.Err() != nil {
					return res, ctx.Err()
				}
				return res, nil
			}
			continue
		}

		outcomes := executeParallelSpecBatch(ctx, base, cfg, repoDir, specDir, tasksPath, slug, batch, maxAttempts, safeEmit)
		batchFailed := false
		for _, r := range outcomes {
			step := r.step
			step.WorktreePath = r.wtPath
			step.Branch = r.branch
			if !step.Verified {
				res.FailedCount++
				batchFailed = true
				res.Steps = append(res.Steps, step)
				continue
			}

			if r.hasChanges {
				if _, mergeErr := gitworktree.Merge(ctx, repoDir, r.wtPath, r.branch, "merge"); mergeErr != nil {
					abortGitMergeIfNeeded(ctx, repoDir)
					step.Verified = false
					step.Err = fmt.Sprintf("merge conflict on %s (worktree kept at %s): %v", r.branch, r.wtPath, mergeErr)
					res.FailedCount++
					batchFailed = true
					res.Steps = append(res.Steps, step)
					continue
				}
			}
			_ = gitworktree.RemoveWorktreeAndBranch(ctx, repoDir, r.wtPath, r.branch, true)

			if markErr := spec.MarkTaskCompleted(tasksPath, r.task); markErr != nil {
				step.Verified = false
				step.Err = markErr.Error()
				res.FailedCount++
				batchFailed = true
				res.Steps = append(res.Steps, step)
				continue
			}
			res.CompletedCount++
			res.Steps = append(res.Steps, step)
			safeEmit(SpecLoopProgress{Task: r.task, Attempt: step.Attempts, MaxAttempts: maxAttempts, Phase: "task_done", Detail: r.task.Description})
		}

		res.RemainingCount = countRemainingTasks(tasksPath)
		if batchFailed {
			res.StoppedReason = "verify_failed"
			safeEmit(SpecLoopProgress{Phase: "stopped", Detail: res.StoppedReason})
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			return res, nil
		}
	}
}

type parallelSliceOutcome struct {
	task       spec.Task
	step       SpecLoopStep
	wtPath     string
	branch     string
	hasChanges bool
}

func executeParallelSpecBatch(
	ctx context.Context,
	base *Session,
	cfg SpecLoopConfig,
	repoDir, specDir, tasksPath, slug string,
	batch []spec.Task,
	maxAttempts int,
	emit func(SpecLoopProgress),
) []parallelSliceOutcome {
	outcomes := make([]parallelSliceOutcome, len(batch))
	sem := make(chan struct{}, maxParallelSpecWorkers)
	var wg sync.WaitGroup

	for i, task := range batch {
		wg.Add(1)
		go func(idx int, t spec.Task) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			// Unique, because a failed slice of an earlier run keeps its branch.
			branchSeed := fmt.Sprintf("spec/%s/slice-%d-%d", sanitizeGitBranchToken(slug), idx+1, time.Now().UnixNano())
			workerCtx := hooks.WithRegistry(ctx, hooks.NewRegistry())
			wtPath, resolvedBranch, _, wtErr := gitworktree.CreateWithBranch(workerCtx, repoDir, branchSeed)
			if wtErr != nil {
				outcomes[idx] = parallelSliceOutcome{
					task: t,
					step: SpecLoopStep{Task: t, Err: fmt.Sprintf("create worktree: %v", wtErr)},
				}
				return
			}

			step := runSingleSpecTaskInDir(workerCtx, base, cfg, wtPath, specDir, tasksPath, slug, t, maxAttempts, false, emit)
			changed := false
			if step.Verified {
				c, cErr := commitWorktreeSlice(workerCtx, wtPath, slug, t)
				if cErr != nil {
					step.Verified = false
					step.Err = cErr.Error()
				} else {
					changed = c || branchHasCommitsAhead(ctx, repoDir, resolvedBranch)
				}
			}
			outcomes[idx] = parallelSliceOutcome{
				task:       t,
				step:       step,
				wtPath:     wtPath,
				branch:     resolvedBranch,
				hasChanges: changed,
			}
		}(i, task)
	}
	wg.Wait()
	return outcomes
}

func failureStopReason(ctx context.Context, step SpecLoopStep) string {
	switch {
	case ctx.Err() != nil:
		return "context_canceled"
	case step.Err != "" && step.VerifyDetail == "":
		return "agent_error"
	default:
		return "verify_failed"
	}
}

func canRunParallelGitWorktrees(ctx context.Context, repoDir string) bool {
	if _, err := gitCmdOutput(ctx, repoDir, "rev-parse", "--is-inside-work-tree"); err != nil {
		return false
	}
	if _, err := gitCmdOutput(ctx, repoDir, "rev-parse", "--verify", "HEAD"); err != nil {
		return false
	}
	dirty, err := gitCmdOutput(ctx, repoDir, "status", "--porcelain", "--", ".", ":(exclude).reflect")
	return err == nil && strings.TrimSpace(dirty) == ""
}

func commitWorktreeSlice(ctx context.Context, wtPath, slug string, task spec.Task) (bool, error) {
	return CommitWorktree(ctx, wtPath, fmt.Sprintf("spec(%s): %s", slug, strings.TrimSpace(task.Description)))
}

// CommitWorktree commits everything an agent left uncommitted in its worktree,
// except .reflect, and reports whether there was anything to commit.
func CommitWorktree(ctx context.Context, wtPath, message string) (bool, error) {
	dirty, err := gitCmdOutput(ctx, wtPath, "status", "--porcelain", "--", ".", ":(exclude).reflect")
	if err != nil {
		return false, fmt.Errorf("worktree status: %w", err)
	}
	if strings.TrimSpace(dirty) == "" {
		return false, nil
	}
	if _, err := gitCmdOutput(ctx, wtPath, "add", "-A", "--", ".", ":(exclude).reflect"); err != nil {
		return false, fmt.Errorf("stage worktree changes: %w", err)
	}
	if _, err := gitCmdWithIdentity(ctx, wtPath, "commit", "-m", message); err != nil {
		return false, fmt.Errorf("commit worktree changes: %w", err)
	}
	return true, nil
}

func gitCmdWithIdentity(ctx context.Context, dir string, args ...string) (string, error) {
	if em, err := gitCmdOutput(ctx, dir, "config", "--get", "user.email"); err != nil || strings.TrimSpace(em) == "" {
		prefixed := append([]string{"-c", "user.name=Reflect", "-c", "user.email=reflect@local"}, args...)
		return gitCmdOutput(ctx, dir, prefixed...)
	}
	return gitCmdOutput(ctx, dir, args...)
}

func branchHasCommitsAhead(ctx context.Context, repoDir, branch string) bool {
	out, err := gitCmdOutput(ctx, repoDir, "rev-list", "--count", "HEAD.."+branch)
	if err != nil {
		return false
	}
	trimmed := strings.TrimSpace(out)
	return trimmed != "" && trimmed != "0"
}

func abortGitMergeIfNeeded(ctx context.Context, repoDir string) {
	if _, err := os.Stat(filepath.Join(repoDir, ".git", "MERGE_HEAD")); err == nil {
		_, _ = gitCmdOutput(ctx, repoDir, "merge", "--abort")
	}
}

func gitCmdOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git binary with structured args
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %v: %s: %w", args, strings.TrimSpace(string(out)), err)
	}
	return string(out), nil
}

func sanitizeGitBranchToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "slice"
	}
	if len(out) > 40 {
		return out[:40]
	}
	return out
}
