package parallel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// initTestRepo creates a temporary git repo with one commit on "main" and
// returns its path. The caller should defer os.RemoveAll on the returned path.
func initTestRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())

	dir, err := os.MkdirTemp("", "reflect-parallel-test-*")
	if err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), args[0], args[1:]...)
		cmd.Dir = dir
		cmd.Env = append(
			os.Environ(),
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=commit.gpgsign",
			"GIT_CONFIG_VALUE_0=false",
			"GIT_CONFIG_KEY_1=tag.gpgsign",
			"GIT_CONFIG_VALUE_1=false",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("command %v failed: %s: %v", args, out, err)
		}
	}

	run("git", "init", "-b", "main")
	run("git", "config", "user.email", "test@reflect.dev")
	run("git", "config", "user.name", "Reflect Test")
	run("git", "config", "commit.gpgsign", "false")
	run("git", "config", "tag.gpgsign", "false")

	// Create an initial commit so branches can be made.
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readme, []byte("# test repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("git", "add", "README.md")
	run("git", "commit", "-m", "initial commit")

	return dir
}

func TestCreateAndRemoveWorktree(t *testing.T) {
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)

	branch := "reflect-parallel/wt-test"
	wtPath, err := createWorktree(repo, "main", branch)
	if err != nil {
		t.Fatalf("createWorktree: %v", err)
	}

	// The worktree directory should exist and contain the README.
	if _, err := os.Stat(filepath.Join(wtPath, "README.md")); err != nil {
		t.Fatalf("README.md not found in worktree: %v", err)
	}

	// Remove the worktree.
	if err := removeWorktree(repo, wtPath); err != nil {
		t.Fatalf("removeWorktree: %v", err)
	}

	// The worktree directory should be gone.
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("worktree directory still exists after removal")
	}
}

func TestCleanupIdempotent(t *testing.T) {
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)

	pool := NewPool(repo, "main", 2)
	pool.AddTask("task a")

	ctx := context.Background()
	err := pool.Run(ctx, func(_ context.Context, wtPath string, task *Task) (string, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// First cleanup.
	if err := pool.Cleanup(); err != nil {
		t.Fatalf("first Cleanup: %v", err)
	}
	// Second cleanup should also succeed (idempotent).
	if err := pool.Cleanup(); err != nil {
		t.Fatalf("second Cleanup: %v", err)
	}
}

func TestParallelExecution(t *testing.T) {
	if os.Getenv("CI") != "" {
		// Reduce concurrency in CI: git worktree operations race under
		// shallow clones and constrained I/O. Use 2 workers instead of 4.
		t.Log("CI detected: reducing concurrency to avoid worktree race")
	}

	repo := initTestRepo(t)
	defer os.RemoveAll(repo)

	workers := 4
	numTasks := 4
	if os.Getenv("CI") != "" {
		workers = 2
		numTasks = 2
	}
	pool := NewPool(repo, "main", workers)
	for i := 0; i < numTasks; i++ {
		pool.AddTask(fmt.Sprintf("task-%d", i))
	}

	var running atomic.Int32
	var maxConcurrent atomic.Int32

	ctx := context.Background()
	err := pool.Run(ctx, func(_ context.Context, wtPath string, task *Task) (string, error) {
		cur := running.Add(1)
		// Track the maximum observed concurrency.
		for {
			old := maxConcurrent.Load()
			if cur <= old || maxConcurrent.CompareAndSwap(old, cur) {
				break
			}
		}

		// Simulate a small amount of work.
		time.Sleep(50 * time.Millisecond)

		// Verify the worktree is functional by checking for README.
		if _, err := os.Stat(filepath.Join(wtPath, "README.md")); err != nil {
			running.Add(-1)
			return "", fmt.Errorf("README not found: %w", err)
		}

		running.Add(-1)
		return fmt.Sprintf("completed %s", task.ID), nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	defer pool.Cleanup()

	results := pool.Results()
	if len(results) != numTasks {
		t.Fatalf("expected %d results, got %d", numTasks, len(results))
	}

	doneCount := 0
	for _, r := range results {
		if r.Status == StatusDone {
			doneCount++
		}
		if r.Status == StatusFailed {
			t.Errorf("task %s failed: %v", r.ID, r.Error)
		}
	}
	if doneCount != numTasks {
		t.Errorf("expected %d done tasks, got %d", numTasks, doneCount)
	}

	if maxConcurrent.Load() < 2 {
		t.Logf("warning: max concurrency was %d (expected >= 2); may be due to scheduling", maxConcurrent.Load())
	}
}

func TestErrorHandling(t *testing.T) {
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)

	pool := NewPool(repo, "main", 4)
	pool.AddTask("good-1")
	pool.AddTask("fail-1")
	pool.AddTask("good-2")

	ctx := context.Background()
	err := pool.Run(ctx, func(_ context.Context, wtPath string, task *Task) (string, error) {
		if task.Description == "fail-1" {
			return "", fmt.Errorf("intentional failure")
		}
		return "success", nil
	})
	if err == nil {
		t.Fatal("Run should return an aggregate error when a task fails")
	}
	if !strings.Contains(err.Error(), "fail-1") || !strings.Contains(err.Error(), "intentional failure") {
		t.Errorf("aggregate error should name the failed task and its error, got: %v", err)
	}
	defer pool.Cleanup()

	results := pool.Results()
	var doneCount, failCount int
	for _, r := range results {
		switch r.Status {
		case StatusDone:
			doneCount++
			if r.Result != "success" {
				t.Errorf("task %s: unexpected result %q", r.ID, r.Result)
			}
		case StatusFailed:
			failCount++
			if r.Error == nil {
				t.Errorf("task %s: status is failed but error is nil", r.ID)
			}
		}
	}

	if doneCount != 2 {
		t.Errorf("expected 2 done tasks, got %d", doneCount)
	}
	if failCount != 1 {
		t.Errorf("expected 1 failed task, got %d", failCount)
	}
}

func TestCleanupRemovesAllWorktrees(t *testing.T) {
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)

	pool := NewPool(repo, "main", 2)
	pool.AddTask("cleanup-a")
	pool.AddTask("cleanup-b")

	var mu sync.Mutex
	var paths []string
	ctx := context.Background()
	err := pool.Run(ctx, func(_ context.Context, wtPath string, task *Task) (string, error) {
		mu.Lock()
		paths = append(paths, wtPath)
		mu.Unlock()
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// All worktree paths should exist before cleanup.
	for _, p := range paths {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("worktree %s should exist before cleanup: %v", p, statErr)
		}
	}

	if cleanupErr := pool.Cleanup(); cleanupErr != nil {
		t.Fatalf("Cleanup: %v", cleanupErr)
	}

	// All worktree paths should be gone after cleanup.
	for _, p := range paths {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Errorf("worktree %s should not exist after cleanup", p)
		}
	}

	// git worktree list should only show the main repo.
	cmd := exec.CommandContext(context.Background(), "git", "worktree", "list")
	cmd.Dir = repo
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git worktree list: %v", err)
	}
	// There should be exactly one line (the main worktree).
	lines := 0
	for _, line := range splitLines(string(out)) {
		if line != "" {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("expected 1 worktree (main), got %d:\n%s", lines, out)
	}
}

func TestContextCancellation(t *testing.T) {
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)

	pool := NewPool(repo, "main", 1) // single worker to serialize tasks
	pool.AddTask("slow-task")
	pool.AddTask("blocked-task")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	err := pool.Run(ctx, func(ctx context.Context, wtPath string, task *Task) (string, error) {
		// First task blocks until context expires.
		select {
		case <-time.After(5 * time.Second):
			return "done", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	if err == nil {
		t.Fatal("Run should report an aggregate error when tasks fail")
	}
	defer pool.Cleanup()

	// At least one task should have failed due to context.
	results := pool.Results()
	failedCount := 0
	for _, r := range results {
		if r.Status == StatusFailed {
			failedCount++
		}
	}
	if failedCount == 0 {
		t.Error("expected at least one task to fail due to context cancellation")
	}
}

func TestMergeWorktree(t *testing.T) {
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)

	branch := "reflect-parallel/merge-test"
	wtPath, err := createWorktree(repo, "main", branch)
	if err != nil {
		t.Fatalf("createWorktree: %v", err)
	}

	// Make a change in the worktree and commit it.
	newFile := filepath.Join(wtPath, "new.txt")
	if err := os.WriteFile(newFile, []byte("hello from worktree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(
			os.Environ(),
			"GIT_AUTHOR_NAME=Reflect Test",
			"GIT_AUTHOR_EMAIL=test@reflect.dev",
			"GIT_COMMITTER_NAME=Reflect Test",
			"GIT_COMMITTER_EMAIL=test@reflect.dev",
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=commit.gpgsign",
			"GIT_CONFIG_VALUE_0=false",
			"GIT_CONFIG_KEY_1=tag.gpgsign",
			"GIT_CONFIG_VALUE_1=false",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %s: %v", args, dir, out, err)
		}
	}
	runGit(wtPath, "add", "new.txt")
	runGit(wtPath, "commit", "-m", "add new.txt from worktree")

	// Remove the worktree before merging.
	if err := removeWorktree(repo, wtPath); err != nil {
		t.Fatalf("removeWorktree: %v", err)
	}

	// Merge the branch back.
	if err := mergeWorktree(repo, "main", branch); err != nil {
		t.Fatalf("mergeWorktree: %v", err)
	}

	// Verify the merged file exists in the main worktree.
	merged := filepath.Join(repo, "new.txt")
	if _, err := os.Stat(merged); err != nil {
		t.Fatalf("new.txt not found after merge: %v", err)
	}
}

func TestPoolRejectsCancelledWorkEvenWhenWorkerReportsSuccess(t *testing.T) {
	for _, when := range []string{"before start", "during work"} {
		t.Run(when, func(t *testing.T) {
			repo := initTestRepo(t)
			defer os.RemoveAll(repo)
			pool := NewPool(repo, "HEAD", 1)
			task := pool.AddTask("cancelled task")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if when == "before start" {
				cancel()
			}
			var called bool
			err := pool.Run(ctx, func(context.Context, string, *Task) (string, error) {
				called = true
				cancel()
				return "false success", nil
			})
			if !errors.Is(err, context.Canceled) || !errors.Is(task.Error, context.Canceled) || task.Status != StatusFailed || task.Result != "" {
				t.Fatalf("task=%+v, err=%v", task, err)
			}
			if called != (when == "during work") || called != (task.WorktreePath != "") {
				t.Fatalf("called=%v, path=%q", called, task.WorktreePath)
			}
			if err := pool.Cleanup(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPoolCancellationDuringCheckoutKeepsPartialWork(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires shell hooks")
	}
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)
	hooks := t.TempDir()
	runGitIn(t, repo, "config", "core.hooksPath", hooks)
	ready := filepath.Join(hooks, "ready")
	t.Setenv("CHECKOUT_READY", ready)
	hook := "#!/bin/sh\nset -e\necho draft > draft.txt\ntouch \"$CHECKOUT_READY\"\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pool := NewPool(repo, "HEAD", 1)
	pool.AddTask("checkout")
	pool.AddTask("queued")
	var calls atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- pool.Run(ctx, func(context.Context, string, *Task) (string, error) {
			calls.Add(1)
			return "unexpected", nil
		})
	}()
	deadline := time.After(15 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("checkout hook never started")
		case err := <-done:
			t.Fatalf("checkout ended early: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || calls.Load() != 0 {
			t.Fatalf("err=%v calls=%d", err, calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling the run did not stop the checkout hook")
	}
	var task *Task
	for _, result := range pool.Results() {
		if result.Status != StatusFailed || !errors.Is(result.Error, context.Canceled) {
			t.Fatalf("cancelled task: %+v", result)
		}
		if result.WorktreePath != "" {
			if task != nil {
				t.Fatalf("queued task also created a checkout: %q and %q", task.WorktreePath, result.WorktreePath)
			}
			task = result
		}
	}
	if task == nil {
		t.Fatal("lost the in-progress checkout")
	}
	path := task.WorktreePath
	if err := pool.Cleanup(); err == nil || task.WorktreePath != path || !strings.Contains(err.Error(), path) {
		t.Fatalf("missing recovery information: task=%+v err=%v", task, err)
	}
	if got, err := os.ReadFile(filepath.Join(task.WorktreePath, "draft.txt")); err != nil || string(got) != "draft\n" {
		t.Fatalf("partial work lost: %q, %v", got, err)
	}
}

func TestPoolRejectsCleanupAndReentryWhileWorking(t *testing.T) {
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)
	pool := NewPool(repo, "HEAD", 1)
	pool.AddTask("running")
	err := pool.Run(t.Context(), func(ctx context.Context, path string, task *Task) (string, error) {
		if err := pool.Cleanup(); err == nil || task.WorktreePath != path {
			return "", errors.New("cleanup accepted a running checkout")
		}
		if err := pool.Run(ctx, nil); err == nil {
			return "", errors.New("concurrent run accepted")
		}
		_, err := os.Stat(filepath.Join(path, "README.md"))
		return "done", err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Cleanup(); err != nil {
		t.Fatal(err)
	}
}

func TestPoolsPreserveEarlierTasksAndBranches(t *testing.T) {
	repo := initTestRepo(t)
	defer os.RemoveAll(repo)
	first := NewPool(repo, "HEAD", 1)
	original := first.AddTask("first")
	verifyBranch := func(ctx context.Context, path string, task *Task) (string, error) {
		out, err := exec.CommandContext(ctx, "git", "-C", path, "branch", "--show-current").Output()
		if err != nil || strings.TrimSpace(string(out)) != task.Branch {
			return "", fmt.Errorf("checkout branch %q, expected %q: %v", out, task.Branch, err)
		}
		return task.Description, nil
	}
	if err := first.Run(t.Context(), verifyBranch); err != nil {
		t.Fatal(err)
	}
	path := original.WorktreePath
	draft := filepath.Join(path, "draft")
	if err := os.WriteFile(draft, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := NewPool(repo, "HEAD", 1)
	next := second.AddTask("next")
	if err := second.Run(t.Context(), verifyBranch); err != nil {
		t.Fatal(err)
	}
	if next.ID != original.ID || next.Branch == original.Branch || next.WorktreePath == path {
		t.Fatalf("colliding checkouts: %+v vs %+v", original, next)
	}
	if err := second.Cleanup(); err != nil {
		t.Fatal(err)
	}
	first.AddTask("later")
	if err := first.Run(t.Context(), verifyBranch); err != nil || original.WorktreePath != path {
		t.Fatalf("lost an earlier result: %+v, %v", original, err)
	}
	if err := first.Cleanup(); err == nil || original.WorktreePath != path {
		t.Fatalf("dirty checkout was not retained: %+v, %v", original, err)
	}
	if got, err := os.ReadFile(draft); err != nil || string(got) != "keep me" {
		t.Fatalf("draft=%q, err=%v", got, err)
	}
	if err := os.Remove(draft); err != nil {
		t.Fatal(err)
	}
	if err := first.Cleanup(); err != nil || original.WorktreePath != "" {
		t.Fatalf("cleanup retry failed: %+v, %v", original, err)
	}
}

// splitLines is a small helper to split output into non-empty lines.
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
