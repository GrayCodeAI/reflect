package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/spec"
	"github.com/GrayCodeAI/reflect/internal/workspace"
)

const (
	defaultBestOfN = 2
	maxBestOfN     = 5
)

// BestOfNConfig configures multi-candidate worktree patch competition with
// deterministic verification scoring (Best-of-N).
type BestOfNConfig struct {
	RepoDir string
	Prompt  string
	// N specifies how many isolated candidates to explore (defaults to 2, capped at 5).
	N int
	// VerifyCmd runs deterministic shell verification in each candidate worktree.
	// Falls back to testrunner.Detect when VerifyCmd and VerifyFn are unset.
	VerifyCmd string
	// VerifyFn overrides shell/testrunner verification when non-nil.
	VerifyFn func(ctx context.Context, workDir string) (passed bool, detail string, err error)
	// CandidateRunner executes candidate index i inside workDir. When nil, a
	// fresh Session via SessionFactory (or subSession from base) streams Prompt.
	CandidateRunner func(ctx context.Context, candidateIdx int, workDir string) (output string, err error)
	SessionFactory  func(candidateIdx int) (*Session, error)
	Sandbox         string
	// ApplyWinner merges the winning verified candidate branch into RepoDir when true.
	ApplyWinner bool
	// KeepWinnerWorktree preserves the winning worktree directory instead of removing it.
	KeepWinnerWorktree bool
}

// BestOfNCandidate summarizes one isolated worktree candidate run.
type BestOfNCandidate struct {
	Index        int
	Branch       string
	WorktreePath string
	Commit       string
	Verified     bool
	VerifyDetail string
	ChangedFiles int
	Output       string
	Err          string
}

// BestOfNResult captures all candidates and the winning selection.
type BestOfNResult struct {
	WinnerIdx  int
	HasWinner  bool
	Applied    bool
	Candidates []BestOfNCandidate
}

// RunBestOfN launches N isolated worktrees from RepoDir HEAD, executes each
// candidate concurrently, verifies every candidate deterministically, selects
// the best passing patch (smallest diff tie-breaker), optionally merges the
// winner into RepoDir, and cleans up losing worktrees.
func RunBestOfN(ctx context.Context, base *Session, cfg BestOfNConfig) (BestOfNResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	repoDir, err := resolveSpecLoopRepoDir(base, cfg.RepoDir)
	if err != nil {
		return BestOfNResult{}, err
	}
	original, err := bestOfNBase(ctx, repoDir)
	if ctx.Err() != nil {
		return BestOfNResult{}, ctx.Err()
	}
	if err != nil {
		return BestOfNResult{}, fmt.Errorf("best-of-n requires a clean git worktree with HEAD under %s: %w", repoDir, err)
	}

	n := cfg.N
	if n <= 0 {
		n = defaultBestOfN
	}
	if n > maxBestOfN {
		n = maxBestOfN
	}

	result := BestOfNResult{WinnerIdx: -1}
	outcomes := make([]BestOfNCandidate, n)
	cleanups := make([]func(), n)
	var wg sync.WaitGroup

	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c := BestOfNCandidate{Index: idx}
			branchName := fmt.Sprintf("bestofn-%d-%d", time.Now().UnixNano(), idx+1)
			wtPath, branch, wtCleanup, wtErr := gitworktree.CreateWithBranch(ctx, repoDir, branchName)
			if wtErr != nil {
				c.Err = fmt.Sprintf("create worktree: %v", wtErr)
				outcomes[idx] = c
				return
			}
			c.WorktreePath = wtPath
			c.Branch = branch
			cleanups[idx] = wtCleanup
			_, _ = workspace.RunWorktreeSetupHook(ctx, repoDir, wtPath, workspace.SetupOptions{})

			out, runErr := runBestOfNCandidate(ctx, base, cfg, idx, wtPath)
			c.Output = out
			if runErr != nil {
				c.Err = runErr.Error()
				outcomes[idx] = c
				return
			}

			passed, detail, vErr := verifyBestOfNCandidate(ctx, cfg, wtPath)
			c.VerifyDetail = detail
			if vErr != nil {
				c.Err = vErr.Error()
				outcomes[idx] = c
				return
			}
			c.Verified = passed
			_, cErr := commitWorktreeSlice(ctx, wtPath, "best-of-n", spec.Task{
				Description: fmt.Sprintf("candidate-%d", idx+1),
			})
			if cErr != nil {
				c.Err = cErr.Error()
				c.Verified = false
				outcomes[idx] = c
				return
			}
			// Pin the revision we evaluated. A branch name can move while
			// another worker is finishing its candidate.
			rev, revErr := gitCmdOutput(ctx, wtPath, "rev-parse", "--verify", "HEAD")
			if revErr != nil {
				c.Err = revErr.Error()
				c.Verified = false
			} else {
				c.Commit = strings.TrimSpace(rev)
				c.ChangedFiles = countChangedFilesAhead(ctx, repoDir, c.Commit)
			}
			outcomes[idx] = c
		}(i)
	}
	wg.Wait()

	result.Candidates = outcomes
	if ctx.Err() != nil {
		return result, withCandidatePaths(ctx.Err(), outcomes)
	}
	ranked := make([]BestOfNCandidate, 0, len(outcomes))
	for _, c := range outcomes {
		if c.Verified && c.Err == "" {
			ranked = append(ranked, c)
		}
	}
	if len(ranked) > 0 {
		sort.SliceStable(ranked, func(i, j int) bool {
			// Prefer non-empty changes if the other made zero changes, then smallest diff.
			if (ranked[i].ChangedFiles > 0) != (ranked[j].ChangedFiles > 0) {
				return ranked[i].ChangedFiles > 0
			}
			if ranked[i].ChangedFiles != ranked[j].ChangedFiles {
				return ranked[i].ChangedFiles < ranked[j].ChangedFiles
			}
			return ranked[i].Index < ranked[j].Index
		})
		result.HasWinner = true
		result.WinnerIdx = ranked[0].Index
	}

	if !result.HasWinner {
		// With nothing to apply, the candidate checkouts are the only
		// record of the attempts. Leave them available for inspection.
		return result, nil
	}
	if cfg.ApplyWinner {
		winner := outcomes[result.WinnerIdx]
		result.Applied, err = applyBestOfNWinner(ctx, repoDir, original, winner)
		if ctx.Err() != nil {
			if err != nil {
				return result, withCandidatePaths(fmt.Errorf("%w: %w", ctx.Err(), err), outcomes)
			}
			return result, withCandidatePaths(ctx.Err(), outcomes)
		}
		if err != nil {
			cleanupBestOfNWorktrees(cleanups, result, true)
			return result, fmt.Errorf("could not apply %s (worktree kept at %s): %w", winner.Branch, winner.WorktreePath, err)
		}
	}

	cleanupBestOfNWorktrees(cleanups, result, cfg.KeepWinnerWorktree)
	return result, nil
}

func withCandidatePaths(err error, candidates []BestOfNCandidate) error {
	var kept []string
	for _, c := range candidates {
		if c.WorktreePath != "" {
			kept = append(kept, c.WorktreePath)
		}
	}
	if len(kept) == 0 {
		return err
	}
	return fmt.Errorf("%w (candidate worktrees kept at %s)", err, strings.Join(kept, ", "))
}

// Include the branch name so switching to another branch at the same commit
// does not redirect an automatic merge. Git resolves MERGE_HEAD for linked
// worktrees too, where .git is a file.
func bestOfNBase(ctx context.Context, repo string) (string, error) {
	if !canRunParallelGitWorktrees(ctx, repo) {
		return "", fmt.Errorf("working tree is not clean")
	}
	if _, err := gitCmdOutput(ctx, repo, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		return "", fmt.Errorf("merge in progress")
	}
	return gitCmdOutput(ctx, repo, "rev-parse", "HEAD", "--symbolic-full-name", "HEAD")
}

func applyBestOfNWinner(ctx context.Context, repo, original string, winner BestOfNCandidate) (bool, error) {
	current, err := bestOfNBase(ctx, repo)
	if err != nil || current != original {
		return false, fmt.Errorf("the project changed during verification")
	}
	branch, err := gitCmdOutput(ctx, repo, "rev-parse", "--verify", "refs/heads/"+winner.Branch)
	if err != nil || strings.TrimSpace(branch) != winner.Commit || !canRunParallelGitWorktrees(ctx, winner.WorktreePath) {
		return false, fmt.Errorf("the candidate changed during verification")
	}
	if strings.HasPrefix(original, winner.Commit+"\n") {
		return false, nil
	}
	if _, err := gitCmdWithIdentity(ctx, repo, "merge", "--no-ff", "--no-edit", winner.Commit); err != nil {
		// Only abort our own merge, even when the caller just canceled.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if head, e := gitCmdOutput(cleanup, repo, "rev-parse", "-q", "--verify", "MERGE_HEAD"); e == nil && strings.TrimSpace(head) == winner.Commit {
			if _, abortErr := gitCmdOutput(cleanup, repo, "merge", "--abort"); abortErr != nil {
				return false, fmt.Errorf("%w (merge abort failed, inspect git status: %w)", err, abortErr)
			}
		}
		return false, err
	}
	return true, nil
}

func runBestOfNCandidate(ctx context.Context, base *Session, cfg BestOfNConfig, idx int, wtPath string) (string, error) {
	if cfg.CandidateRunner != nil {
		return cfg.CandidateRunner(ctx, idx, wtPath)
	}
	var sub *Session
	var err error
	if cfg.SessionFactory != nil {
		sub, err = cfg.SessionFactory(idx)
	} else {
		sub, err = newFreshSpecSliceSession(base, wtPath, "best-of-n", SpecLoopConfig{Sandbox: cfg.Sandbox}, spec.Task{Description: "best-of-n"}, idx+1)
	}
	if err != nil {
		return "", err
	}
	sub.SetWorkingDir(wtPath)
	if sub.Tools() != nil {
		sub.Tools().SetWorkingDir(wtPath)
	}
	sub.SetAllowedDirs([]string{wtPath})
	prompt := fmt.Sprintf("Candidate #%d of %d — solve cleanly and concisely in %s:\n\n%s", idx+1, max(cfg.N, 1), filepath.Clean(wtPath), cfg.Prompt)
	return executeFreshSpecSlice(ctx, sub, prompt)
}

func verifyBestOfNCandidate(ctx context.Context, cfg BestOfNConfig, wtPath string) (bool, string, error) {
	if cfg.VerifyFn != nil {
		return cfg.VerifyFn(ctx, wtPath)
	}
	return runSpecSliceVerify(ctx, SpecLoopConfig{VerifyCmd: cfg.VerifyCmd}, spec.Task{}, wtPath)
}

func countChangedFilesAhead(ctx context.Context, repoDir, branch string) int {
	out, err := gitCmdOutput(ctx, repoDir, "diff", "--name-only", "HEAD.."+branch)
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func cleanupBestOfNWorktrees(cleanups []func(), res BestOfNResult, keepWinner bool) {
	for idx, fn := range cleanups {
		if fn == nil {
			continue
		}
		if keepWinner && res.HasWinner && idx == res.WinnerIdx {
			continue
		}
		fn()
	}
}
