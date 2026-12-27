package parallel

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

// createWorktree creates a new git worktree at a temporary path on a new branch
// derived from baseBranch. It returns the absolute path to the worktree directory.
func createWorktree(repoDir, baseBranch, branchName string) (string, error) {
	return createWorktreeContext(context.Background(), repoDir, baseBranch, branchName)
}

// An interrupted checkout can already contain work, for example from a
// post-checkout hook. Return its path even on failure so callers can recover it.
func createWorktreeContext(ctx context.Context, repoDir, baseBranch, branchName string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Create a temp directory for the worktree.
	dir, err := os.MkdirTemp("", "reflect-wt-*")
	if err != nil {
		return "", fmt.Errorf("mkdtemp: %w", err)
	}

	wtPath := filepath.Join(dir, "work")
	cmd := exec.CommandContext(ctx, "git", "worktree", "add", "-b", branchName, "--", wtPath, baseBranch) // #nosec G204 -- fixed git executable
	cmd.Dir = repoDir
	out, err := procgroup.CombinedOutput(cmd)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		if _, statErr := os.Lstat(wtPath); !os.IsNotExist(statErr) {
			return wtPath, fmt.Errorf("git worktree add (kept at %s): %s: %w", wtPath, strings.TrimSpace(string(out)), err)
		}
		_ = os.Remove(dir) // only an empty temporary parent
		return "", fmt.Errorf("git worktree add: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return wtPath, nil
}

func branchExists(ctx context.Context, repoDir, branch string) bool {
	cmd := exec.CommandContext(ctx, "git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch) // #nosec G204 -- fixed git executable
	cmd.Dir = repoDir
	return procgroup.Run(cmd) == nil
}

// removeWorktree leaves the branch available for a later merge.
func removeWorktree(repoDir, worktreePath string) error {
	if err := removeCheckout(repoDir, worktreePath); err != nil {
		return err
	}
	parent := filepath.Dir(worktreePath)
	if filepath.Base(worktreePath) == "work" && strings.HasPrefix(filepath.Base(parent), "reflect-wt-") {
		_ = os.Remove(parent) // only our empty temporary parent
	}
	return nil
}

// Let Git protect dirty and locked checkouts. Never delete a directory
// ourselves when Git refuses to remove it.
func removeCheckout(repoDir, path string) error {
	if info, err := os.Lstat(path); err == nil && !info.IsDir() {
		return fmt.Errorf("worktree path %q is no longer a directory", path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "worktree", "remove", "--", path) // #nosec G204 -- fixed git executable
	cmd.Dir = repoDir
	if out, err := procgroup.CombinedOutput(cmd); err != nil {
		if _, statErr := os.Lstat(path); os.IsNotExist(statErr) {
			return nil
		}
		return fmt.Errorf("git worktree remove (kept at %s): %s: %w", path, strings.TrimSpace(string(out)), err)
	}
	return nil
}

// mergeWorktree merges the task branch back into the base branch.
// The caller must ensure no uncommitted changes exist in the main repo.
func mergeWorktree(repoDir, baseBranch, taskBranch string) error {
	// Checkout the base branch.
	checkout := exec.CommandContext(context.Background(), "git", "checkout", baseBranch) // #nosec G204 -- fixed git executable
	checkout.Dir = repoDir
	if out, err := checkout.CombinedOutput(); err != nil {
		return fmt.Errorf("git checkout %s: %s: %w", baseBranch, strings.TrimSpace(string(out)), err)
	}

	// Merge the task branch.
	// #nosec G204 -- binary is the fixed string "git"; taskBranch comes from internal caller state, not raw external input
	merge := exec.CommandContext(context.Background(), "git", "merge", "--no-ff", taskBranch, "-m",
		fmt.Sprintf("Merge parallel task branch %s", taskBranch))
	merge.Dir = repoDir
	if out, err := merge.CombinedOutput(); err != nil {
		return fmt.Errorf("git merge %s: %s: %w", taskBranch, strings.TrimSpace(string(out)), err)
	}

	return nil
}
