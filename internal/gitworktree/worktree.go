// Package gitworktree creates and removes isolated git worktrees for subagents.
package gitworktree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Create makes a new git worktree under the repo's .reflect/worktrees directory.
// branch is created from HEAD if non-empty; otherwise a unique branch name is used.
// Cleanup is best-effort and leaves dirty, locked or replaced checkouts alone.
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
	if out, e := gitTrim(ctx, repoDir, "rev-parse", "--is-inside-work-tree"); e != nil {
		return "", "", nil, fmt.Errorf("not a git repository: %s", out)
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		branch = fmt.Sprintf("reflect-subagent-%d", time.Now().UnixNano())
	} else if err := validateBranchName(branch); err != nil {
		return "", "", nil, err
	}
	dirName := strings.ReplaceAll(branch, "/", "-")
	if _, e := gitRaw(ctx, repoDir, "check-ref-format", "--branch", branch); e != nil || !filepath.IsLocal(dirName) || dirName == "." {
		return "", "", nil, fmt.Errorf("invalid worktree branch name %q", branch)
	}
	// Do not follow a repository-provided symlink outside the checkout.
	base := repoDir
	for _, part := range []string{".reflect", "worktrees"} {
		base = filepath.Join(base, part)
		if e := os.Mkdir(base, 0o700); e != nil && !os.IsExist(e) {
			return "", "", nil, e
		}
		if info, e := os.Lstat(base); e != nil || !info.IsDir() {
			return "", "", nil, fmt.Errorf("expected a worktree directory at %q", base)
		}
	}

	// Reserve even an empty destination exclusively. Branches like feat/a
	// and feat-a map to the same path, as do simultaneous requests.
	path = filepath.Join(base, dirName)
	if e := os.Mkdir(path, 0o700); e != nil {
		return "", "", nil, fmt.Errorf("reserve worktree %q: %w", path, e)
	}
	owned, e := os.Lstat(path)
	if e != nil || !owned.IsDir() {
		return "", "", nil, fmt.Errorf("lost worktree reservation at %q", path)
	}
	sameDirectory := func() bool {
		now, err := os.Lstat(path)
		return err == nil && os.SameFile(owned, now)
	}
	if out, e := gitTrim(ctx, repoDir, "worktree", "add", "-b", branch, path, "HEAD"); e != nil {
		if sameDirectory() {
			_ = os.Remove(path) // only an empty reservation, never a partial checkout
		}
		return "", "", nil, fmt.Errorf("git worktree add: %s: %w", out, e)
	}
	gitFile := filepath.Join(path, ".git")
	marker, e := os.Lstat(gitFile)
	if e != nil || !marker.Mode().IsRegular() || !sameDirectory() {
		return "", "", nil, fmt.Errorf("worktree changed during creation at %q", path)
	}
	cleanup = sync.OnceFunc(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// The path may now belong to another checkout. Let Git refuse
		// dirty or locked worktrees and never fall back to filesystem deletion.
		current, err := os.Lstat(gitFile)
		if err != nil || !sameDirectory() || !os.SameFile(marker, current) || !marker.ModTime().Equal(current.ModTime()) {
			return
		}
		if ref, err := gitTrim(cctx, path, "symbolic-ref", "--quiet", "HEAD"); err != nil || ref != "refs/heads/"+branch {
			return
		}
		if _, err := gitRaw(cctx, repoDir, "worktree", "remove", path); err != nil {
			return
		}
		// An explicitly discarded candidate can contain unmerged commits.
		_, _ = gitRaw(cctx, repoDir, "branch", "-D", branch)
	})
	return path, branch, cleanup, nil
}

func validateBranchName(branch string) error {
	if branch == "" || branch == "." || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") ||
		strings.HasPrefix(branch, "-") || strings.Contains(branch, "..") || strings.ContainsAny(branch, " \t\n\r\\~^:?*[]@") {
		return fmt.Errorf("invalid worktree branch name %q", branch)
	}
	return nil
}
