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
	if !canRunParallelGitWorktrees(ctx, repoDir) {
		return BestOfNResult{}, fmt.Errorf("best-of-n requires a clean git worktree with HEAD under %s", repoDir)
	}

	n := cfg.N
	if n <= 0 {
		n = defaultBestOfN
	}
	if n > maxBestOfN {
		n = maxBestOfN
	}

	var result BestOfNResult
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
			changed, cErr := commitWorktreeSlice(ctx, wtPath, "best-of-n", spec.Task{
				Description: fmt.Sprintf("candidate-%d", idx+1),
			})
			if cErr != nil {
				c.Err = cErr.Error()
				c.Verified = false
				outcomes[idx] = c
				return
			}
			if changed || branchHasCommitsAhead(ctx, repoDir, branch) {
				c.ChangedFiles = countChangedFilesAhead(ctx, repoDir, branch)
			}
			outcomes[idx] = c
		}(i)
	}
	wg.Wait()

	result.Candidates = outcomes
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

	if result.HasWinner && cfg.ApplyWinner {
		winner := outcomes[result.WinnerIdx]
		if winner.ChangedFiles > 0 || branchHasCommitsAhead(ctx, repoDir, winner.Branch) {
			if _, mErr := gitCmdWithIdentity(ctx, repoDir, "merge", "--no-ff", "--no-edit", winner.Branch); mErr != nil {
				abortGitMergeIfNeeded(ctx, repoDir)
				cleanupBestOfNWorktrees(cleanups, result, cfg.KeepWinnerWorktree)
				return result, fmt.Errorf("merge best-of-n winner %s: %w", winner.Branch, mErr)
			}
			result.Applied = true
		}
	}

	cleanupBestOfNWorktrees(cleanups, result, cfg.KeepWinnerWorktree)
	return result, nil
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
