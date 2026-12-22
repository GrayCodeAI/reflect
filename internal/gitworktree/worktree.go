// Package gitworktree creates and removes isolated git worktrees for subagents.
package gitworktree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Create makes a new git worktree under the repo's .reflect/worktrees directory.
// branch is created from HEAD if non-empty; otherwise a unique branch name is used.
// Returns absolute path and a cleanup function (best-effort remove).
func Create(ctx context.Context, repoDir, branch string) (path string, cleanup func(), err error) {
	path, _, cleanup, err = CreateWithBranch(ctx, repoDir, branch)
	return path, cleanup, err
}

// CreateWithBranch creates an isolated git worktree under `.reflect/worktrees`
// and returns (worktreePath, resolvedBranchName, cleanupFn, err).
// Callers that want to keep the child's branch/commits for review simply skip
// invoking cleanup on success.
func CreateWithBranch(ctx context.Context, repoDir, branch string) (path string, resolvedBranch string, cleanup func(), err error) {
	repoDir, err = filepath.Abs(repoDir)
	if err != nil {
		return "", "", nil, err
	}
	// Ensure we are in a git repo.
	if out, e := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "--is-inside-work-tree").CombinedOutput(); e != nil { // #nosec G204 -- fixed git executable
		return "", "", nil, fmt.Errorf("not a git repository: %s", strings.TrimSpace(string(out)))
	}
	base := filepath.Join(repoDir, ".reflect", "worktrees")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", "", nil, err
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		branch = fmt.Sprintf("reflect-subagent-%d", time.Now().UnixNano())
	} else if err := validateBranchName(branch); err != nil {
		return "", "", nil, err
	}
	dirName := strings.ReplaceAll(branch, "/", "-")
	path = filepath.Join(base, dirName)

	// Git refuses a branch or directory that is in use. Never clear the
	// directory first: it may hold another agent's uncommitted work.
	// #nosec G204 -- fixed git binary; path/branch validated above
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "worktree", "add", "-b", branch, path, "HEAD")
	if out, e := cmd.CombinedOutput(); e != nil {
		return "", "", nil, fmt.Errorf("git worktree add: %s: %w", strings.TrimSpace(string(out)), e)
	}
	cleanup = func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = exec.CommandContext(cctx, "git", "-C", repoDir, "worktree", "remove", "--force", path).Run() // #nosec G204 -- fixed git executable
		_ = os.RemoveAll(path)
		// Best-effort branch delete (ignore if checked out elsewhere).
		_ = exec.CommandContext(cctx, "git", "-C", repoDir, "branch", "-D", branch).Run() // #nosec G204 -- fixed git executable
	}
	return path, branch, cleanup, nil
}

func validateBranchName(branch string) error {
	if strings.HasPrefix(branch, "-") || strings.Contains(branch, "..") || strings.ContainsAny(branch, " \t\n\r\\~^:?*[]@") {
		return fmt.Errorf("invalid worktree branch name %q", branch)
	}
	return nil
}
