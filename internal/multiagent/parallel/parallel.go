package parallel

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Status represents the current state of a parallel task.
type Status int

const (
	StatusPending Status = iota
	StatusRunning
	StatusDone
	StatusFailed
)

// Task represents a single unit of work that will execute in its own git worktree.
type Task struct {
	ID           string
	Description  string
	Branch       string // reflect-parallel/{ID}, with a suffix when already taken
	WorktreePath string // filesystem path to the worktree
	Status       Status
	Error        error
	Result       string // summary of what was done
}

// Pool manages parallel task execution using isolated git worktrees.
type Pool struct {
	repoDir    string
	baseBranch string
	tasks      []*Task
	maxWorkers int
	mu         sync.Mutex
	gitMu      sync.Mutex
	nextID     int
	running    bool
}

// NewPool creates a parallel execution pool rooted at the given git repo.
// maxWorkers caps the number of concurrent goroutines; if <= 0 it defaults to 4.
func NewPool(repoDir string, baseBranch string, maxWorkers int) *Pool {
	if maxWorkers <= 0 {
		maxWorkers = 4
	}
	return &Pool{
		repoDir:    repoDir,
		baseBranch: baseBranch,
		maxWorkers: maxWorkers,
	}
}

// AddTask queues a task for parallel execution and returns it.
// The task ID and branch name are auto-generated.
func (p *Pool) AddTask(description string) *Task {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.nextID++
	id := fmt.Sprintf("task-%d", p.nextID)
	t := &Task{
		ID:          id,
		Description: description,
		Branch:      fmt.Sprintf("reflect-parallel/%s", id),
		Status:      StatusPending,
	}
	p.tasks = append(p.tasks, t)
	return t
}

// Run executes pending tasks in parallel, each in its own git worktree.
// Later calls leave earlier results and recovery paths intact.
// workFn receives the worktree path and task, and returns a result summary.
// Tasks that fail do not prevent other tasks from completing; the returned
// error aggregates every failed task so callers are not left with silent
// failures.
func (p *Pool) Run(ctx context.Context, workFn func(ctx context.Context, worktreePath string, task *Task) (string, error)) error {
	p.mu.Lock()
	if p.running {
		p.mu.Unlock()
		return errors.New("parallel pool is already running")
	}
	p.running = true
	var tasks []*Task
	for _, task := range p.tasks {
		if task.Status == StatusPending {
			tasks = append(tasks, task)
		}
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.running = false
		p.mu.Unlock()
	}()

	if len(tasks) == 0 {
		return ctx.Err()
	}

	// Determine effective concurrency: min(len(tasks), maxWorkers).
	workers := len(tasks)
	if workers > p.maxWorkers {
		workers = p.maxWorkers
	}

	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup

	for _, t := range tasks {
		wg.Add(1)
		go func(task *Task) {
			defer wg.Done()

			// Acquire semaphore slot.
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				p.mu.Lock()
				task.Status = StatusFailed
				task.Error = ctx.Err()
				p.mu.Unlock()
				return
			}
			defer func() { <-sem }()

			p.mu.Lock()
			task.Status = StatusRunning
			p.mu.Unlock()

			// Create worktree. Git serializes updates to shared worktree metadata,
			// so avoid racing branch/worktree creation across workers.
			p.gitMu.Lock()
			branch := task.Branch
			wtPath, err := createWorktreeContext(ctx, p.repoDir, p.baseBranch, branch)
			// Another pool may still own this task's default branch. Retry
			// only a confirmed collision, never a partially created checkout.
			if err != nil && wtPath == "" && ctx.Err() == nil && branch == "reflect-parallel/"+task.ID && branchExists(ctx, p.repoDir, branch) {
				branch += "-" + generateID()
				wtPath, err = createWorktreeContext(ctx, p.repoDir, p.baseBranch, branch)
			}
			p.gitMu.Unlock()

			p.mu.Lock()
			task.Branch = branch
			task.WorktreePath = wtPath
			p.mu.Unlock()

			var result string
			if err != nil {
				err = fmt.Errorf("create worktree: %w", err)
			} else if ctx.Err() == nil {
				result, err = workFn(ctx, wtPath, task)
			}

			p.mu.Lock()
			if err == nil {
				err = ctx.Err()
			} else if stopped := ctx.Err(); stopped != nil && !errors.Is(err, stopped) {
				err = errors.Join(err, stopped)
			}
			if err != nil {
				task.Status = StatusFailed
				task.Error = err
			} else {
				task.Status = StatusDone
				task.Result = result
			}
			p.mu.Unlock()
		}(t)
	}

	wg.Wait()

	var errs []error
	for _, t := range tasks {
		if t.Status == StatusFailed {
			errs = append(errs, fmt.Errorf("task %q failed: %w", t.Description, t.Error))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return ctx.Err()
}

// Results returns all tasks (completed, failed, or pending).
func (p *Pool) Results() []*Task {
	p.mu.Lock()
	defer p.mu.Unlock()

	out := make([]*Task, len(p.tasks))
	copy(out, p.tasks)
	return out
}

// Cleanup removes clean worktrees, retaining paths when Git refuses removal.
// It is idempotent and can be retried after saving outstanding work.
func (p *Pool) Cleanup() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		return errors.New("cannot remove worktrees while the parallel pool is running")
	}

	var errs []error
	for _, t := range p.tasks {
		if t.WorktreePath == "" {
			continue
		}
		if err := removeWorktree(p.repoDir, t.WorktreePath); err != nil {
			errs = append(errs, err)
			continue
		}
		t.WorktreePath = ""
	}
	return errors.Join(errs...)
}
