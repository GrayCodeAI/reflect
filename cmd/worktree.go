package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/spf13/cobra"
)

// worktree manages git worktrees: list, add, clear.
// Listing and clearing use `git worktree list --porcelain` so every
// worktree is visible, not only agent-managed ones under
// .reflect/worktrees. `clear` by default removes only worktrees under
// .reflect/worktrees; --all removes every non-main worktree.

var (
	worktreeCwd     string
	worktreeBranch  string
	worktreeForce   string
	worktreeDetach  bool
	worktreeQuiet   bool
	worktreeAll     bool
	worktreeDryRun  bool
	worktreeJSON    bool
	worktreeDiscard bool
)

var worktreeCmd = &cobra.Command{
	Use:     "worktree [list|add|clear] [path] [commit]",
	Aliases: []string{"wt"},
	Short:   "List, add, or clear git worktrees",
	Long: `Manage git worktrees.

  worktree            list all worktrees for this repository
  worktree list       same as above (--json for machine output)
  worktree add <path> create a worktree at <path>
  worktree clear      remove worktrees under .reflect/worktrees and their
                      branches
  worktree clear --all remove every non-main worktree
  worktree clear -n   dry-run: print what would be removed

clear keeps worktrees with uncommitted changes or unmerged commits
unless --force is given. It never deletes the branch of a worktree
outside .reflect/worktrees.

add options: -b <branch> create a branch, -B <branch> create or reset
it, -d detach HEAD, -C <dir> repository to add from.`,
	Args: cobra.ArbitraryArgs,
	RunE: runWorktree,
}

func init() {
	f := worktreeCmd.Flags()
	f.StringVarP(&worktreeCwd, "cwd", "C", "", "repository/base directory (add)")
	f.StringVarP(&worktreeBranch, "branch", "b", "", "create a new branch (add)")
	f.StringVarP(&worktreeForce, "force-branch", "B", "", "create or reset a branch (add)")
	f.BoolVarP(&worktreeDetach, "detach", "d", false, "detach HEAD (add)")
	f.BoolVarP(&worktreeQuiet, "quiet", "q", false, "suppress add output")
	f.BoolVar(&worktreeAll, "all", false, "clear: remove every non-main worktree, including live entries")
	f.BoolVar(&worktreeDiscard, "force", false, "clear: also remove worktrees with uncommitted changes or unmerged commits")
	f.BoolVarP(&worktreeDryRun, "dry-run", "n", false, "clear: print what would be removed without touching the filesystem")
	f.BoolVarP(&worktreeJSON, "json", "j", false, "emit machine-readable JSON")
	rootCmd.AddCommand(worktreeCmd)
}

type worktreeEntry struct {
	Path     string `json:"path"`
	Head     string `json:"head,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Bare     bool   `json:"bare,omitempty"`
	Managed  bool   `json:"managed,omitempty"` // under .reflect/worktrees
	Prunable bool   `json:"prunable,omitempty"`
}

func runWorktree(cmd *cobra.Command, args []string) error {
	action := "list"
	if len(args) > 0 {
		switch args[0] {
		case "list", "add", "clear":
			action = args[0]
			args = args[1:]
		default:
			return fmt.Errorf("unknown worktree action %q (list, add, or clear)", args[0])
		}
	}
	ctx := cmd.Context()
	switch action {
	case "list":
		return runWorktreeList(cmd, ctx)
	case "add":
		return runWorktreeAdd(cmd, ctx, args)
	case "clear":
		return runWorktreeClear(cmd, ctx)
	}
	return nil
}

func worktreeRepoDir() (string, error) {
	dir := worktreeCwd
	if dir == "" {
		if d, err := os.Getwd(); err == nil {
			dir = d
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if _, err := exec.CommandContext(context.Background(), "git", "-C", abs, "rev-parse", "--is-inside-work-tree").CombinedOutput(); err != nil { // #nosec G204 -- fixed git binary; branch/path validated above
		return "", fmt.Errorf("not a git repository: %s: %w", abs, err)
	}
	return abs, nil
}

func runWorktreeList(cmd *cobra.Command, ctx context.Context) error {
	repo, err := worktreeRepoDir()
	if err != nil {
		return err
	}
	entries, err := listWorktreesPorcelain(ctx, repo)
	if err != nil {
		return err
	}
	if worktreeJSON {
		out, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	if len(entries) == 0 {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No worktrees found.")
		return nil
	}
	for _, e := range entries {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), formatWorktreeEntry(e))
	}
	return nil
}

func formatWorktreeEntry(e worktreeEntry) string {
	var parts []string
	parts = append(parts, e.Path)
	if e.Branch != "" {
		parts = append(parts, "branch="+e.Branch)
	} else if e.Detached {
		parts = append(parts, "detached")
	}
	if e.Head != "" {
		parts = append(parts, "HEAD="+e.Head[:min(7, len(e.Head))])
	}
	if e.Managed {
		parts = append(parts, "managed")
	}
	if e.Bare {
		parts = append(parts, "bare")
	}
	if e.Prunable {
		parts = append(parts, "prunable")
	}
	return strings.Join(parts, "  ")
}

func listWorktreesPorcelain(ctx context.Context, repo string) ([]worktreeEntry, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", repo, "worktree", "list", "--porcelain").Output() // #nosec G204 -- fixed git binary
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %w", err)
	}
	managedRoot := string(filepath.Separator) + filepath.Join(".reflect", "worktrees") + string(filepath.Separator)
	var entries []worktreeEntry
	var cur *worktreeEntry
	flush := func() {
		if cur != nil {
			cur.Managed = strings.Contains(filepath.FromSlash(cur.Path), managedRoot)
			entries = append(entries, *cur)
			cur = nil
		}
	}
	for _, line := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &worktreeEntry{Path: strings.TrimPrefix(line, "worktree ")}
		case cur != nil && strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case cur != nil && strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(line, "branch refs/heads/")
		case cur != nil && line == "detached":
			cur.Detached = true
		case cur != nil && line == "bare":
			cur.Bare = true
		case cur != nil && line == "prunable":
			cur.Prunable = true
		}
	}
	flush()
	return entries, nil
}

func runWorktreeAdd(cmd *cobra.Command, ctx context.Context, args []string) error {
	if worktreeBranch != "" && worktreeForce != "" {
		return fmt.Errorf("options '-b' and '-B' cannot be used together")
	}
	if len(args) == 0 {
		return fmt.Errorf("worktree add requires a path")
	}
	target := args[0]
	commit := ""
	if len(args) > 1 {
		commit = args[1]
	}
	repo, err := worktreeRepoDir()
	if err != nil {
		return err
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	if info, statErr := os.Stat(absTarget); statErr == nil {
		if info.IsDir() {
			entries, _ := os.ReadDir(absTarget)
			if len(entries) > 0 {
				return fmt.Errorf("fatal: '%s' already exists", target)
			}
		} else {
			return fmt.Errorf("fatal: '%s' already exists", target)
		}
	}
	branch := worktreeBranch
	if branch == "" {
		branch = worktreeForce
	}
	if branch != "" {
		if err := gitworktreeValidateBranch(branch); err != nil {
			return err
		}
		if out, err := exec.CommandContext(ctx, "git", "-C", repo, "branch", "--list", "--format=%(refname)", branch).Output(); err != nil { // #nosec G204 -- fixed git binary; branch/path validated above
			return fmt.Errorf("git branch list: %w", err)
		} else if len(bytes.TrimSpace(out)) > 0 && worktreeBranch != "" {
			return fmt.Errorf("fatal: a branch named '%s' already exists", branch)
		}
		if worktreeForce != "" {
			_ = exec.CommandContext(ctx, "git", "-C", repo, "branch", "-f", branch, firstNonEmpty(commit, "HEAD")).Run() // #nosec G204 -- fixed git binary; branch/path validated above
		} else {
			if out, err := exec.CommandContext(ctx, "git", "-C", repo, "branch", branch, firstNonEmpty(commit, "HEAD")).CombinedOutput(); err != nil { // #nosec G204 -- fixed git binary; branch/path validated above
				return fmt.Errorf("git branch %s: %s: %w", branch, strings.TrimSpace(string(out)), err)
			}
		}
	}
	ref := branch
	if ref == "" {
		ref = firstNonEmpty(commit, "HEAD")
	}
	if worktreeDetach && branch == "" {
		ref = firstNonEmpty(commit, "HEAD")
	}
	argsGit := []string{"worktree", "add"}
	if worktreeDetach {
		argsGit = append(argsGit, "--detach")
	}
	argsGit = append(argsGit, absTarget)
	if ref != "" {
		argsGit = append(argsGit, ref)
	}
	if out, err := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, argsGit...)...).CombinedOutput(); err != nil { // #nosec G204 -- fixed git binary; args validated above
		return fmt.Errorf("git worktree add: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if !worktreeQuiet {
		head, _ := exec.CommandContext(ctx, "git", "-C", absTarget, "rev-parse", "--short", "HEAD").Output() // #nosec G204 -- fixed git binary; branch/path validated above
		if branch != "" {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Preparing worktree (checking out '%s')\n", branch)
		} else if worktreeDetach {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Preparing worktree (detached HEAD %s)\n", strings.TrimSpace(string(head)))
		} else {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Preparing worktree (checking out '%s')\n", ref)
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "HEAD is now at %s\n", strings.TrimSpace(string(head)))
	}
	return nil
}

func gitworktreeValidateBranch(branch string) error {
	if strings.HasPrefix(branch, "-") || strings.Contains(branch, "..") || strings.ContainsAny(branch, " \t\n\r\\~^:?*[]@") {
		return fmt.Errorf("invalid worktree branch name %q", branch)
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func runWorktreeClear(cmd *cobra.Command, ctx context.Context) error {
	repo, err := worktreeRepoDir()
	if err != nil {
		return err
	}
	entries, err := listWorktreesPorcelain(ctx, repo)
	if err != nil {
		return err
	}
	var targets []worktreeEntry
	for i, e := range entries {
		// Git lists the main worktree first. It is never removed, nor is the
		// worktree this runs in.
		if i == 0 || e.Bare || e.Path == repo {
			continue
		}
		if worktreeAll || e.Managed {
			targets = append(targets, e)
		}
	}
	if worktreeDryRun {
		for _, e := range targets {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "would remove %s\n", e.Path)
		}
		return nil
	}
	removed, failed := 0, 0
	for _, e := range targets {
		branch := e.Branch
		if !e.Managed {
			branch = "" // the user's own
		}
		if err := gitworktree.RemoveWorktreeAndBranch(ctx, repo, e.Path, branch, worktreeDiscard); err != nil {
			failed++
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "failed to remove %s: %v\n", e.Path, err)
			continue
		}
		removed++
	}
	if worktreeJSON {
		out, err := json.MarshalIndent(map[string]int{"removed": removed, "failed": failed}, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
	} else {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Removed %d worktree(s), %d failed.\n", removed, failed)
	}
	if failed > 0 {
		return fmt.Errorf("worktree clear: %d worktree(s) could not be removed", failed)
	}
	return nil
}
