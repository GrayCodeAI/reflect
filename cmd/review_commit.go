package cmd

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Resolve every ref before creating a review. The stored identity and the diff
// must describe the same commit even if the branch subsequently moves.
func resolveReviewCommit(ctx context.Context, ref string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "--end-of-options", ref+"^{commit}").Output() // #nosec G204 -- fixed git command, ref follows --end-of-options
	if err != nil {
		return "", fmt.Errorf("cannot resolve %q to a commit: %w", ref, err)
	}
	sha := strings.TrimSpace(string(out))
	if len(sha) != 40 && len(sha) != 64 {
		return "", fmt.Errorf("git returned an invalid commit ID for %q", ref)
	}
	return sha, nil
}

func getCommitDiff(ctx context.Context, sha string) (string, error) {
	// Compare a root commit to the empty tree, and a merge to its first
	// parent. Suppress the commit header so empty commits really are empty.
	out, err := exec.CommandContext(ctx, "git", "diff-tree", "--root", "--no-commit-id", "--diff-merges=first-parent", "-r", "-p", sha, "--").Output() // #nosec G204 -- sha was resolved by git rev-parse
	if err != nil {
		return "", fmt.Errorf("git diff for %s: %w", sha, err)
	}
	return string(out), nil
}
