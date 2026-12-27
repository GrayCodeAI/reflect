package mission

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

// Review pins the input and output of a verified wave. Branch names are
// navigation aids only. Later workers and diffs use immutable object IDs.
type Review struct {
	Base     string   `json:"base"`
	Features []string `json:"features"`
	Branch   string   `json:"branch,omitempty"`
	CommitID string   `json:"commit_id,omitempty"`
	Status   string   `json:"status"`
	Detail   string   `json:"detail,omitempty"`
}

// WithCombinedVerification also checks interactions between successful
// implementations and passes the verified revision to the next wave.
func WithCombinedVerification() StagedOption {
	return func(c *stagedConfig) { c.combine = true }
}

func (m *Mission) workerBase() string {
	if n := len(m.Reviews); n > 0 && m.Reviews[n-1].Status == "passed" {
		return m.Reviews[n-1].CommitID
	}
	return m.Config.BaseBranch
}

func (m *Mission) reviewWave(ctx context.Context, features []*Feature, verify VerifyFunc) (err error) {
	var active []*Feature
	for _, f := range features {
		// A feature failure already blocks this wave.
		if f.Status != FeatureCompleted {
			return nil
		}
		if len(f.Attempts) > 0 {
			active = append(active, f)
		}
	}
	if len(active) == 0 {
		return nil
	}
	base := m.workerBase()
	m.Reviews = append(m.Reviews, Review{Base: base, Status: "pending"})
	review := &m.Reviews[len(m.Reviews)-1]
	defer func() {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			review.Status = "failed"
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				review.Status = "interrupted"
			}
			review.Detail = verifyloop.Snippet(err.Error(), 1500)
		} else {
			review.Status = "passed"
		}
	}()
	for _, f := range active {
		review.Features = append(review.Features, f.ID)
	}
	if !fullObjectID.MatchString(base) {
		return errors.New("mission review requires a pinned base commit")
	}
	var commits []string
	for _, f := range active {
		if f.Handoff == nil || !fullObjectID.MatchString(f.Handoff.CommitID) {
			return fmt.Errorf("missing commit for %s", f.ID)
		}
		id := f.Handoff.CommitID
		if _, err := reviewGit(ctx, m.Config.RepoDir, "merge-base", "--is-ancestor", base, id); err != nil {
			return fmt.Errorf("cannot confirm %s descends from %s: %w", f.ID, base, err)
		}
		commits = append(commits, id)
	}
	if len(active) == 1 {
		// The feature check already exercised this exact tree, including
		// all changes inherited from the previous wave.
		review.CommitID, review.Branch = commits[0], active[0].Branch
		return nil
	}
	candidate := commits[0]
	for _, id := range commits[1:] {
		if id == base || id == candidate {
			continue
		}
		if candidate == base {
			candidate = id
			continue
		}
		candidate, err = mergeForReview(ctx, m.Config.RepoDir, m.ID, candidate, id)
		if err != nil {
			return err
		}
	}
	branch := fmt.Sprintf("reflect-review/%s/wave-%d", m.ID, len(m.Reviews))
	// An empty old value requires the ref to be absent, even on a retry.
	if _, err = reviewGit(ctx, m.Config.RepoDir, "update-ref", "--no-deref", "refs/heads/"+branch, candidate, ""); err != nil {
		return fmt.Errorf("create %s: %w", branch, err)
	}
	review.CommitID, review.Branch = candidate, branch
	m.Status = StatusVerifying
	if err = m.persistState(); err != nil {
		return err
	}
	var goals strings.Builder
	for _, f := range m.Features {
		if f.Status == FeatureCompleted && f.Handoff != nil {
			fmt.Fprintf(&goals, "- %s: %s %s\n", f.ID, f.Description, f.ExpectedBehavior)
		}
	}
	combined := Feature{ID: "combined", Description: "Review the combined changes for interactions and regressions.", ExpectedBehavior: goals.String(), Branch: branch}
	checkCtx, cancel := m.workerContext(ctx)
	defer cancel()
	passed, detail, err := verify(checkCtx, &combined, &Handoff{CommitID: candidate})
	if checkCtx.Err() != nil {
		return checkCtx.Err()
	}
	if err != nil {
		return fmt.Errorf("combined verification: %w", err)
	}
	review.Detail = verifyloop.Snippet(detail, 1500)
	if !passed {
		return fmt.Errorf("combined verification failed: %s", review.Detail)
	}
	return nil
}

var fullObjectID = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")

// Git's merge-tree and commit-tree work entirely in the object database.
// Conflict trees with markers must never become a review commit.
func mergeForReview(ctx context.Context, dir, id, left, right string) (string, error) {
	tree, err := reviewGit(ctx, dir, "merge-tree", "--write-tree", "--name-only", "--no-messages", left, right)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			_, paths, _ := strings.Cut(tree, "\n")
			return "", fmt.Errorf("merge conflict between %s and %s: %s", left, right, verifyloop.Snippet(paths, 900))
		}
		return "", fmt.Errorf("cannot combine commits with git merge-tree: %w", err)
	}
	if !fullObjectID.MatchString(tree) {
		return "", errors.New("git merge-tree returned an invalid tree ID")
	}
	commit, err := reviewGit(ctx, dir, "-c", "user.name=Reflect", "-c", "user.email=reflect@localhost", "commit-tree", tree, "-p", left, "-p", right, "-m", "Combine mission "+id+" for review")
	if err != nil {
		return "", err
	}
	if !fullObjectID.MatchString(commit) {
		return "", errors.New("git commit-tree returned an invalid commit ID")
	}
	return commit, nil
}

// Keep diagnostics separate from machine-readable Git output, including
// warnings from the operator's own Git configuration.
func reviewGit(ctx context.Context, dir string, args ...string) (string, error) {
	// #nosec G204 -- fixed git executable; args are internal mission parameters, not shell-invoked
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	var out, diagnostic reviewOutput
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	err := procgroup.Run(cmd)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return out.String(), fmt.Errorf("git %s: %w %s", args[0], err, verifyloop.Snippet(diagnostic.String(), 500))
	}
	if out.truncated {
		return "", errors.New("review exceeds 1 MiB. Use --stat or inspect individual files with git diff")
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

type reviewOutput struct {
	b         strings.Builder
	truncated bool
}

func (w *reviewOutput) String() string { return w.b.String() }
func (w *reviewOutput) Write(p []byte) (int, error) {
	n := min(len(p), (1<<20)-w.b.Len())
	if n < len(p) {
		w.truncated = true
	}
	w.b.Write(p[:n])
	return len(p), nil
}

func (m *Mission) ReviewSummary() string {
	var b strings.Builder
	for _, r := range m.Reviews {
		if len(r.Features) == 1 && r.Status == "passed" {
			continue
		}
		fmt.Fprintf(&b, "Combined review (%s) · %s\n", strings.Join(r.Features, ", "), r.Status)
		if r.CommitID != "" {
			fmt.Fprintf(&b, "  %s %s\n", r.Branch, r.CommitID)
		}
		if r.Detail != "" {
			fmt.Fprintf(&b, "  %s\n", r.Detail)
		}
	}
	return b.String()
}

// ReviewCommit excludes a stale passing wave if a later feature failed.
// A rejected combined candidate is still a useful object to inspect.
func (m *Mission) ReviewCommit() string {
	if len(m.Reviews) == 0 {
		if m.Status == StatusInterrupted && len(m.Features) == 1 && m.Checking != "" {
			f := m.Features[0]
			if m.Checking == f.ID && f.Handoff != nil {
				return f.Handoff.CommitID
			}
		}
		return ""
	}
	last := m.Reviews[len(m.Reviews)-1]
	if last.Status == "passed" && m.Status != StatusCompleted {
		return ""
	}
	return last.CommitID
}

// ReviewTarget resolves recorded object IDs only in their original project.
func (m *Mission) ReviewTarget(dir, feature string, attempt int) (string, string, error) {
	here, err := os.Stat(dir)
	if err != nil {
		return "", "", err
	}
	origin, err := os.Stat(m.Config.RepoDir)
	if err != nil || !os.SameFile(here, origin) {
		return "", "", errors.New("run this command from the mission's original directory")
	}
	base, tip := m.Config.BaseBranch, ""
	if feature == "" {
		if attempt != 0 {
			return "", "", errors.New("--attempt requires --feature")
		}
		tip = m.ReviewCommit()
		if tip == "" {
			return "", "", errors.New("no combined commit available. Select --feature ID from mission lineage")
		}
	} else {
		if _, active := m.Active[feature]; active && attempt == 0 {
			return "", "", errors.New("unfinished checkout. Inspect mission lineage or select an earlier --attempt")
		}
		var f *Feature
		for i := range m.Features {
			if m.Features[i].ID == feature {
				f = &m.Features[i]
				break
			}
		}
		if f == nil || len(f.Attempts) == 0 {
			return "", "", errors.New("feature has no recorded attempts")
		}
		if attempt < 0 || attempt > len(f.Attempts) {
			return "", "", fmt.Errorf("choose an attempt from 1 to %d", len(f.Attempts))
		}
		if attempt == 0 {
			base = f.Attempts[0].Base
			tip = f.Attempts[len(f.Attempts)-1].CommitID
		} else {
			a := f.Attempts[attempt-1]
			base, tip = a.Base, a.CommitID
		}
	}
	if !fullObjectID.MatchString(base) || !fullObjectID.MatchString(tip) {
		return "", "", errors.New("missing pinned commits. Inspect the retained branch or worktree with mission lineage")
	}
	return base, tip, nil
}

// ReviewDiff shows committed content only. An explicit attempt compares that
// repair against its own input, while a feature includes all of its repairs.
func (m *Mission) ReviewDiff(ctx context.Context, dir, feature string, attempt int, stat bool) (string, error) {
	base, tip, err := m.ReviewTarget(dir, feature, attempt)
	if err != nil {
		return "", err
	}
	return m.commitDiff(ctx, dir, base, tip, stat)
}

func (m *Mission) RecoveryDiff(ctx context.Context, dir, commit string, stat bool) (string, error) {
	d, err := m.RecoveryTarget(dir, commit)
	if err != nil {
		return "", err
	}
	if d.Staged == "" || d.Staged == d.Commit {
		return m.commitDiff(ctx, dir, d.Base, d.Commit, stat)
	}
	staged, err := m.commitDiff(ctx, dir, d.Base, d.Staged, stat)
	if err != nil {
		return "", err
	}
	working, err := m.commitDiff(ctx, dir, d.Staged, d.Commit, stat)
	if err != nil {
		return "", err
	}
	return "Staged changes\n" + staged + "\nWorking tree changes\n" + working, nil
}

func (m *Mission) commitDiff(ctx context.Context, dir, base, tip string, stat bool) (string, error) {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--stat"}
	if !stat {
		args = append(args, "--patch")
	}
	args = append(args, base, tip, "--")
	delta, err := reviewGit(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	if delta == "" {
		delta = "No committed changes."
	}
	return fmt.Sprintf("Mission %s (%s) · committed changes\n%s..%s\n%s\n", m.ID, m.Status, base, tip, verifyloop.Redact(delta)), nil
}
