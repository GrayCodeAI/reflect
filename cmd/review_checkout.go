package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// A refinement uses one linked worktree for the whole loop. Review records
// stay in the original project, where Git can also see the linked commits.
type reviewCheckout struct {
	root   string
	dir    string
	branch string
}

func openReviewCheckout(root string, isolated bool) (reviewCheckout, error) {
	co := reviewCheckout{root: root, dir: root}
	if !isolated {
		return co, nil
	}
	head, err := co.head()
	if err != nil {
		return reviewCheckout{}, err
	}
	co.branch = "reflect-review/" + head[:8] + "-" + randomHex(4)
	co.dir, err = createExecWorktree(root, head, co.branch)
	if err != nil {
		return reviewCheckout{}, fmt.Errorf("create review worktree: %w", err)
	}
	return co, nil
}

func (co reviewCheckout) close() {
	if co.branch != "" {
		// The exec cleanup helper preserves dirty worktrees and the branch.
		cleanupExecWorktree(co.root, co.dir, co.branch)
	}
}

func (co reviewCheckout) head() (string, error) {
	head, err := workGit(co.dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	if len(head) != 40 && len(head) != 64 {
		return "", fmt.Errorf("invalid review HEAD in %s", co.dir)
	}
	if co.branch != "" {
		branch, err := workGit(co.dir, "symbolic-ref", "-q", "HEAD")
		if err != nil || branch != "refs/heads/"+co.branch {
			return "", fmt.Errorf("review worktree is no longer on %s", co.branch)
		}
	}
	return head, nil
}

// A successful subprocess alone does not prove that any edits were committed.
// Return the actual commits to review, including intermediate fixes.
func (co reviewCheckout) apply(store *ReviewStore, id int64, run func(*ReviewRecord) error) ([]string, error) {
	review, err := store.Get(id)
	if err != nil {
		return nil, err
	}
	if !review.canFix() {
		return nil, fmt.Errorf("review #%d has no open findings (status %s)", id, review.Status)
	}
	before, err := co.head()
	if err != nil {
		return nil, err
	}
	if err := run(review); err != nil {
		return nil, err
	}
	after, err := co.head()
	if err != nil {
		return nil, err
	}
	if before == after {
		return nil, fmt.Errorf("no new commit for review #%d, leaving it open", id)
	}
	changes, err := workGit(co.dir, "diff", "--name-only", "-z", before, after, "--")
	if err != nil {
		return nil, err
	}
	if changes == "" {
		return nil, fmt.Errorf("no committed changes for review #%d, leaving it open", id)
	}
	// Include parents to distinguish a new chain of commits from a branch
	// switch or rewrite. Only the first parent is used for merge diffs.
	log, err := workGit(co.dir, "rev-list", "--reverse", "--first-parent", "--parents", before+".."+after)
	if err != nil {
		return nil, err
	}
	var commits []string
	parent := before
	for _, line := range strings.Split(log, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != parent {
			return nil, fmt.Errorf("unexpected history change during fix for review #%d", id)
		}
		parent = fields[0]
		commits = append(commits, parent)
	}
	if len(commits) == 0 {
		return nil, fmt.Errorf("unexpected history change during fix for review #%d", id)
	}
	if err := store.SetStatus(id, ReviewStatusFixed); err != nil {
		return nil, err
	}
	return commits, nil
}

func (co reviewCheckout) fix(ctx context.Context, store *ReviewStore, id int64, model string) ([]string, error) {
	return co.apply(store, id, func(r *ReviewRecord) error {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		args := []string{"exec", "--auto", "full"}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, buildFixPrompt(r))
		cmd := exec.CommandContext(ctx, executable, args...) // #nosec G204 -- the current Reflect executable
		cmd.Dir = co.dir
		cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("reflect exec: %w", err)
		}
		return nil
	})
}
