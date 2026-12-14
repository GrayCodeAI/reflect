package gitworktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const maxDiffBytes = 256 * 1024

// WorktreeInfo describes the git state of a child session's worktree relative
// to the repository's base branch.
type WorktreeInfo struct {
	Path          string   `json:"path"`
	Exists        bool     `json:"exists"`
	Branch        string   `json:"branch,omitempty"`
	BaseBranch    string   `json:"base_branch,omitempty"`
	CommitsAhead  int      `json:"commits_ahead"`
	DirtyFiles    []string `json:"dirty_files,omitempty"`
	StatSummary   string   `json:"stat_summary,omitempty"`
	HasConflicts  bool     `json:"has_conflicts,omitempty"`
	ConflictFiles []string `json:"conflict_files,omitempty"`
}

// Inspect inspects a worktree directory and compares its branch + working tree
// against baseRef (defaulting to repoDir's current HEAD branch or commit).
func Inspect(ctx context.Context, repoDir, wtPath, baseRef string) (WorktreeInfo, error) {
	info := WorktreeInfo{Path: wtPath}
	if strings.TrimSpace(wtPath) == "" {
		return info, nil
	}
	st, err := os.Stat(wtPath)
	if err != nil || !st.IsDir() {
		return info, nil
	}
	info.Exists = true

	branch, err := gitTrim(ctx, wtPath, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return info, fmt.Errorf("inspect worktree branch: %w", err)
	}
	info.Branch = branch

	if strings.TrimSpace(baseRef) == "" && strings.TrimSpace(repoDir) != "" {
		if b, bErr := gitTrim(ctx, repoDir, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil && b != "" && b != "HEAD" {
			baseRef = b
		} else if h, hErr := gitTrim(ctx, repoDir, "rev-parse", "HEAD"); hErr == nil {
			baseRef = h
		}
	}
	info.BaseBranch = baseRef

	if statusOut, sErr := gitRaw(ctx, wtPath, "status", "--porcelain"); sErr == nil {
		for _, line := range strings.Split(strings.TrimRight(statusOut, "\r\n"), "\n") {
			if strings.TrimSpace(line) != "" {
				info.DirtyFiles = append(info.DirtyFiles, strings.TrimSpace(line))
			}
		}
	}

	compareRoot := repoDir
	if strings.TrimSpace(compareRoot) == "" {
		compareRoot = wtPath
	}

	if baseRef != "" && branch != "" && branch != "HEAD" {
		if cntStr, cErr := gitTrim(ctx, compareRoot, "rev-list", "--count", baseRef+".."+branch); cErr == nil {
			if n, convErr := strconv.Atoi(cntStr); convErr == nil {
				info.CommitsAhead = n
			}
		}
		if stat, dErr := gitTrim(ctx, compareRoot, "diff", "--stat", baseRef+"..."+branch); dErr == nil && stat != "" {
			info.StatSummary = stat
		}
		conflicts, hasConf := detectMergeConflicts(ctx, compareRoot, baseRef, branch)
		info.HasConflicts = hasConf
		info.ConflictFiles = conflicts
	}

	if len(info.DirtyFiles) > 0 {
		if dirtyStat, dErr := gitTrim(ctx, wtPath, "diff", "--stat"); dErr == nil && dirtyStat != "" {
			if info.StatSummary != "" {
				info.StatSummary += "\n(uncommitted)\n" + dirtyStat
			} else {
				info.StatSummary = "(uncommitted)\n" + dirtyStat
			}
		}
	}

	return info, nil
}

// Diff returns the combined committed diff (baseRef...branch) plus any
// uncommitted changes inside wtPath, truncated safely at maxDiffBytes.
func Diff(ctx context.Context, repoDir, wtPath, baseRef string) (string, error) {
	info, err := Inspect(ctx, repoDir, wtPath, baseRef)
	if err != nil {
		return "", err
	}
	if !info.Exists {
		return "", fmt.Errorf("worktree directory %q no longer exists", wtPath)
	}
	compareRoot := repoDir
	if strings.TrimSpace(compareRoot) == "" {
		compareRoot = wtPath
	}

	var b strings.Builder
	if info.BaseBranch != "" && info.Branch != "" && info.Branch != "HEAD" {
		if committed, dErr := gitRaw(ctx, compareRoot, "diff", info.BaseBranch+"..."+info.Branch); dErr == nil && strings.TrimSpace(committed) != "" {
			fmt.Fprintf(&b, "=== Committed changes (%s...%s) ===\n%s\n", info.BaseBranch, info.Branch, committed)
		}
	}
	if working, wErr := gitRaw(ctx, wtPath, "diff", "HEAD"); wErr == nil && strings.TrimSpace(working) != "" {
		fmt.Fprintf(&b, "=== Uncommitted changes in %s ===\n%s\n", wtPath, working)
	}
	if untracked, uErr := gitTrim(ctx, wtPath, "ls-files", "--others", "--exclude-standard"); uErr == nil && untracked != "" {
		fmt.Fprintf(&b, "=== Untracked files ===\n%s\n", untracked)
	}
	out := b.String()
	if out == "" {
		return "No changes compared to " + info.BaseBranch + ".", nil
	}
	if len(out) > maxDiffBytes {
		out = out[:maxDiffBytes] + "\n... (diff truncated at 256 KiB)"
	}
	return strings.TrimRight(out, "\n"), nil
}

// Merge merges branch into the current checked-out branch of repoDir using
// strategy ("merge" | "squash" | "ff", default "merge"). It refuses if repoDir
// has uncommitted changes or if wtPath still has uncommitted changes.
func Merge(ctx context.Context, repoDir, wtPath, branch, strategy string) (string, error) {
	if strings.TrimSpace(repoDir) == "" {
		return "", errors.New("repository directory is required")
	}
	if strings.TrimSpace(branch) == "" || branch == "HEAD" {
		return "", errors.New("valid child branch name is required")
	}
	if err := validateBranchName(branch); err != nil {
		return "", err
	}
	if repoDirty, err := gitTrim(ctx, repoDir, "status", "--porcelain", "--", ".", ":(exclude).reflect"); err == nil && repoDirty != "" {
		return "", errors.New("main working tree has uncommitted changes — commit or stash before merging a child branch")
	}
	if strings.TrimSpace(wtPath) != "" {
		if st, err := os.Stat(wtPath); err == nil && st.IsDir() {
			if wtDirty, err := gitTrim(ctx, wtPath, "status", "--porcelain"); err == nil && wtDirty != "" {
				return "", fmt.Errorf("child worktree %s has uncommitted changes — commit them via /resume first", wtPath)
			}
		}
	}

	mergeMode := strings.ToLower(strings.TrimSpace(strategy))
	if mergeMode == "" {
		mergeMode = "merge"
	}

	var args []string
	switch mergeMode {
	case "ff", "fast-forward":
		args = []string{"merge", "--ff-only", branch}
	case "squash":
		args = []string{"merge", "--squash", branch}
	case "merge", "merge-commit":
		args = []string{"merge", "--no-ff", branch, "-m", fmt.Sprintf("Merge child branch %s", branch)}
	default:
		return "", fmt.Errorf("unsupported merge strategy %q (use ff, squash, or merge)", strategy)
	}

	out, err := gitRaw(ctx, repoDir, args...)
	if err != nil {
		return "", fmt.Errorf("git merge (%s): %s: %w", mergeMode, strings.TrimSpace(out), err)
	}
	if mergeMode == "squash" {
		if cOut, cErr := gitRaw(ctx, repoDir, "commit", "-m", fmt.Sprintf("Squash merge child branch %s", branch)); cErr != nil {
			return "", fmt.Errorf("git commit (squash): %s: %w", strings.TrimSpace(cOut), cErr)
		}
	}
	summary := strings.TrimSpace(out)
	if summary == "" {
		summary = fmt.Sprintf("Merged %s (%s).", branch, mergeMode)
	}
	return summary, nil
}

// RemoveWorktreeAndBranch removes a child worktree directory and deletes its
// branch. Without force=true, it refuses when the worktree has uncommitted
// changes or the branch has commits not merged into HEAD.
func RemoveWorktreeAndBranch(ctx context.Context, repoDir, wtPath, branch string, force bool) error {
	if strings.TrimSpace(repoDir) == "" {
		return errors.New("repository directory is required")
	}
	absRepo, err := filepath.Abs(repoDir)
	if err != nil {
		return err
	}

	if wtPath != "" {
		if st, statErr := os.Stat(wtPath); statErr == nil && st.IsDir() {
			if !force {
				if dirty, _ := gitTrim(ctx, wtPath, "status", "--porcelain"); dirty != "" {
					return fmt.Errorf("worktree %s has uncommitted changes (pass --force to discard)", wtPath)
				}
			}
		}
	}

	if branch != "" && branch != "HEAD" {
		if err := validateBranchName(branch); err != nil {
			return err
		}
		if !force {
			if cnt, cErr := gitTrim(ctx, absRepo, "rev-list", "--count", "HEAD.."+branch); cErr == nil && cnt != "0" && cnt != "" {
				return fmt.Errorf("branch %s has %s unmerged commit(s) (merge first or pass --force)", branch, cnt)
			}
		}
	}

	if wtPath != "" {
		if st, statErr := os.Stat(wtPath); statErr == nil && st.IsDir() {
			rmArgs := []string{"worktree", "remove"}
			if force {
				rmArgs = append(rmArgs, "--force")
			}
			rmArgs = append(rmArgs, wtPath)
			if out, rmErr := gitRaw(ctx, absRepo, rmArgs...); rmErr != nil {
				return fmt.Errorf("git worktree remove: %s: %w", strings.TrimSpace(out), rmErr)
			}
		}
	}
	_, _ = gitRaw(ctx, absRepo, "worktree", "prune")

	if branch != "" && branch != "HEAD" {
		flag := "-d"
		if force {
			flag = "-D"
		}
		if out, brErr := gitRaw(ctx, absRepo, "branch", flag, branch); brErr != nil {
			// Ignore if branch was already deleted.
			if !strings.Contains(out, "not found") {
				return fmt.Errorf("git branch %s: %s: %w", flag, strings.TrimSpace(out), brErr)
			}
		}
	}
	return nil
}

func detectMergeConflicts(ctx context.Context, repoDir, baseRef, branch string) ([]string, bool) {
	// git merge-tree --write-tree exits 1 on conflict and prints conflicted paths (Git 2.38+).
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "merge-tree", "--write-tree", baseRef, branch) // #nosec G204 -- fixed git binary; branch validated
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil, false
	}
	text := string(out)
	if !strings.Contains(text, "CONFLICT") {
		// Older git versions without --write-tree should not report false conflicts.
		return nil, false
	}
	var conflicts []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "CONFLICT") {
			conflicts = append(conflicts, strings.TrimSpace(line))
		}
	}
	return conflicts, true
}

func gitRaw(ctx context.Context, dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", full...) // #nosec G204 -- fixed git binary
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func gitTrim(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitRaw(ctx, dir, args...)
	return strings.TrimSpace(out), err
}
