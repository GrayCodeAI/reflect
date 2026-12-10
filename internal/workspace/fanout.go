package workspace

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Best-of-N compare + apply (P1-6/G16 hardening of `reflect exec --fanout`).
//
// Invariants, enforced here and in tests:
//   - Reflect NEVER auto-merges and never creates a merge commit. Applying a
//     human-picked winner is fast-forward (`git merge --ff-only`) or a
//     cherry-pick of exactly the branch's commits onto HEAD — nothing else.
//   - Conflicts are detected read-only first (git merge-tree) and surfaced
//     per candidate; a conflicting candidate's plan is "blocked" and
//     ApplyCandidate returns ErrHumanRequired without touching HEAD.
//   - The recommendation is a heuristic score WITH evidence per candidate.
//     HumanRequired is always true: the human picks.

const (
	VerifyPass   = "pass"
	VerifyFail   = "fail"
	VerifyNotRun = "not run"
)

const (
	ApplyFastForward = "fast-forward"
	ApplyCherryPick  = "cherry-pick"
	ApplyBlocked     = "blocked"
	ApplyNone        = "none"
)

// Candidate is one fan-out attempt (mirrors cmd's fanoutAttempt shape).
type Candidate struct {
	Attempt   int      `json:"attempt"`
	Branch    string   `json:"branch"`
	Worktree  string   `json:"worktree"`
	OK        bool     `json:"ok"`
	Error     string   `json:"error,omitempty"`
	TokensIn  int      `json:"tokens_in,omitempty"`
	TokensOut int      `json:"tokens_out,omitempty"`
	Turns     int      `json:"turns_taken,omitempty"`
	Duration  string   `json:"duration,omitempty"`
	Model     string   `json:"model,omitempty"`
	CostUSD   *float64 `json:"cost_usd,omitempty"` // when the host knows it
	Setup     string   `json:"setup,omitempty"`    // worktree setup-hook outcome
}

// CandidateReport is a Candidate enriched with collected evidence.
type CandidateReport struct {
	Candidate
	Diffstat     string   `json:"diffstat,omitempty"`
	HasDiffstat  bool     `json:"has_diffstat"`
	DiffFiles    int      `json:"diff_files,omitempty"`
	Insertions   int      `json:"insertions,omitempty"`
	Deletions    int      `json:"deletions,omitempty"`
	Verify       string   `json:"verify"`
	VerifyDetail string   `json:"verify_detail,omitempty"`
	Conflicts    []string `json:"conflicts,omitempty"`
	ApplyMethod  string   `json:"apply_method"`
	ApplyDetail  string   `json:"apply_detail,omitempty"`
	Score        int      `json:"score"`
	Evidence     []string `json:"evidence,omitempty"`
}

func (c CandidateReport) TotalTokens() int { return c.TokensIn + c.TokensOut }

// CompareReport is the structured best-of-N comparison.
type CompareReport struct {
	Base                  string            `json:"base"`
	Candidates            []CandidateReport `json:"candidates"`
	RecommendedAttempt    int               `json:"recommended_attempt"` // 0 = none eligible
	RecommendationReasons []string          `json:"recommendation_reasons"`
	HumanRequired         bool              `json:"human_required"`
}

// ApplyPlan is a read-only apply recipe; nothing has been executed yet.
type ApplyPlan struct {
	Method    string   `json:"method"`
	Branch    string   `json:"branch"`
	Commits   []string `json:"commits,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
	Commands  []string `json:"commands,omitempty"`
	Reason    string   `json:"reason"`
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git binary; args are internal git plumbing + branch names from fan-out state
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

var shortstatRe = regexp.MustCompile(`(\d+) files? changed(?:, (\d+) insertions?\(\+\))?(?:, (\d+) deletions?\(-\))?`)

// ParseShortstat parses `git diff --shortstat` output ("2 files changed,
// 10 insertions(+), 3 deletions(-)"). ok=false for empty/garbage input.
func ParseShortstat(s string) (files, ins, del int, ok bool) {
	m := shortstatRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, 0, 0, false
	}
	files, _ = strconv.Atoi(m[1])
	if m[2] != "" {
		ins, _ = strconv.Atoi(m[2])
	}
	if m[3] != "" {
		del, _ = strconv.Atoi(m[3])
	}
	return files, ins, del, true
}

// CollectCandidate fills diffstat + apply-plan evidence for one candidate.
// Diffstat is taken from the candidate WORKTREE against base (so uncommitted
// agent work counts; untracked files are not counted by git diff — noted in
// evidence), falling back to the branch diff when no worktree exists.
// Verify is left for the caller (it may run a verify command); Recommend
// does the ranking. Collect is read-only: it never mutates the repo.
func CollectCandidate(ctx context.Context, repoDir, base string, c Candidate) CandidateReport {
	r := CandidateReport{Candidate: c, Verify: VerifyNotRun, ApplyMethod: ApplyNone}
	if c.Branch == "" {
		r.Evidence = append(r.Evidence, "no branch (worktree creation failed)")
		return r
	}
	diffstat := ""
	if c.Worktree != "" {
		if out, err := runGit(ctx, c.Worktree, "diff", "--shortstat", base); err == nil {
			diffstat = out
		}
	}
	if diffstat == "" {
		if out, err := runGit(ctx, repoDir, "diff", "--shortstat", base+"..."+c.Branch); err == nil {
			diffstat = out
		}
	}
	if f, ins, del, ok := ParseShortstat(diffstat); ok {
		r.HasDiffstat, r.DiffFiles, r.Insertions, r.Deletions = true, f, ins, del
		r.Diffstat = diffstat
	} else if diffstat == "" {
		r.Diffstat = "no changes vs base (or empty)"
	} else {
		r.Diffstat = "unavailable: " + diffstat
	}
	plan, _ := PlanApply(ctx, repoDir, c.Branch)
	r.ApplyMethod = plan.Method
	r.ApplyDetail = plan.Reason
	r.Conflicts = plan.Conflicts
	return r
}

// PlanApply computes how candidateBranch could be applied onto HEAD in
// repoDir — fast-forward or cherry-pick only — WITHOUT mutating anything.
// Conflict detection uses `git merge-tree --write-tree` (git >= 2.38);
// any doubt resolves to blocked/human-required, never to a guess.
func PlanApply(ctx context.Context, repoDir, branch string) (ApplyPlan, error) {
	plan := ApplyPlan{Method: ApplyBlocked, Branch: branch}
	if strings.TrimSpace(branch) == "" {
		plan.Reason = "no candidate branch to apply"
		return plan, nil
	}
	headRef, err := runGit(ctx, repoDir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		plan.Reason = "cannot resolve HEAD: " + headRef
		return plan, nil
	}
	if headRef == branch {
		plan.Reason = "candidate branch is already checked out as HEAD"
		return plan, nil
	}
	if status, err := runGit(ctx, repoDir, "status", "--porcelain"); err == nil && status != "" {
		plan.Reason = "main worktree is dirty — commit or stash those changes before applying a fan-out winner"
		return plan, nil
	}
	ahead, err := runGit(ctx, repoDir, "rev-list", "--reverse", "HEAD.."+branch)
	if err != nil {
		plan.Reason = "cannot list commits ahead of HEAD for " + branch + ": " + ahead
		return plan, nil
	}
	if strings.TrimSpace(ahead) == "" {
		plan.Reason = "no commits ahead of HEAD on " + branch + " — agent work may still be uncommitted in its worktree; commit it on the branch first"
		return plan, nil
	}
	commits := strings.Fields(ahead)

	// Fast-forward iff HEAD is an ancestor of the branch.
	if _, err := runGit(ctx, repoDir, "merge-base", "--is-ancestor", "HEAD", branch); err == nil {
		plan.Method = ApplyFastForward
		plan.Commits = commits
		plan.Commands = []string{"git merge --ff-only " + branch}
		plan.Reason = fmt.Sprintf("fast-forward %s onto HEAD (%d commit(s))", branch, len(commits))
		return plan, nil
	}

	// Otherwise: would a cherry-pick of those commits conflict?
	treeOut, err := runGit(ctx, repoDir, "merge-tree", "--write-tree", "--name-only", "HEAD", branch)
	if err != nil {
		// git merge-tree exits 1 on conflicts and prints the conflicted
		// file list after the tree OID; other failures are ambiguous.
		if exitCodeOf(err) == 1 {
			plan.Conflicts = parseMergeTreeConflicts(treeOut)
			plan.Reason = "cherry-pick would conflict — resolve manually; Reflect will not auto-merge"
			if len(plan.Conflicts) > 0 {
				plan.Reason += " (conflicts: " + strings.Join(plan.Conflicts, ", ") + ")"
			}
			return plan, nil
		}
		plan.Reason = "cannot verify cherry-pick cleanliness (git merge-tree unavailable?): " + firstLine(treeOut)
		return plan, nil
	}
	plan.Method = ApplyCherryPick
	plan.Commits = commits
	for _, sha := range commits {
		plan.Commands = append(plan.Commands, "git cherry-pick "+shortSHA(sha))
	}
	plan.Reason = fmt.Sprintf("cherry-pick %d commit(s) from %s onto HEAD (clean merge-tree check)", len(commits), branch)
	return plan, nil
}

func parseMergeTreeConflicts(out string) []string {
	// Format: "<tree-oid>\n<conflicted-file>...\n\n<messages>".
	lines := strings.Split(out, "\n")
	var files []string
	for i, ln := range lines {
		if i == 0 || ln == "" {
			if i > 0 && ln == "" {
				break
			}
			continue
		}
		files = append(files, strings.TrimSpace(ln))
	}
	return files
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ApplyCandidate applies a human-picked branch (ff or cherry-pick only).
// A blocked plan returns ErrHumanRequired and mutates nothing. A failed
// cherry-pick is aborted immediately; a merge commit is never created.
func ApplyCandidate(ctx context.Context, repoDir, branch string) (ApplyPlan, error) {
	plan, err := PlanApply(ctx, repoDir, branch)
	if err != nil {
		return plan, err
	}
	switch plan.Method {
	case ApplyFastForward:
		out, err := runGit(ctx, repoDir, "merge", "--ff-only", branch)
		if err != nil {
			return plan, fmt.Errorf("fast-forward %s: %s: %w", branch, out, err)
		}
		return plan, nil
	case ApplyCherryPick:
		for _, sha := range plan.Commits {
			out, err := runGit(ctx, repoDir, "cherry-pick", sha)
			if err != nil {
				_, _ = runGit(ctx, repoDir, "cherry-pick", "--abort")
				return plan, fmt.Errorf("cherry-pick %s failed and was aborted: %s: %w (human must resolve)", shortSHA(sha), out, err)
			}
		}
		return plan, nil
	default:
		return plan, fmt.Errorf("%w: %s", ErrHumanRequired, plan.Reason)
	}
}

// Recommend scores candidates deterministically and fills Evidence,
// Score, RecommendedAttempt. Heuristic, WITH evidence, never silent:
//   - run failed or no branch        → ineligible
//   - apply plan blocked/conflicts   → ineligible (cannot apply cleanly)
//   - verify pass +50 / fail −50; run ok +10
//   - tie-breaks: fewer diff files, fewer total tokens, lower attempt
//
// HumanRequired is always true — the recommendation is advice, not action.
func Recommend(report *CompareReport) {
	report.HumanRequired = true
	report.RecommendedAttempt = 0
	report.RecommendationReasons = nil

	lowestTokens := -1
	for i := range report.Candidates {
		c := &report.Candidates[i]
		c.Evidence = nil
		if c.OK {
			c.Evidence = append(c.Evidence, "run ok")
		} else if c.Error != "" {
			c.Evidence = append(c.Evidence, "run failed: "+c.Error)
		} else {
			c.Evidence = append(c.Evidence, "run failed")
		}
		if c.HasDiffstat {
			c.Evidence = append(c.Evidence, "diffstat: "+c.Diffstat)
		} else if c.Diffstat != "" {
			c.Evidence = append(c.Evidence, c.Diffstat)
		}
		switch c.Verify {
		case VerifyPass:
			c.Evidence = append(c.Evidence, "verify: pass")
		case VerifyFail:
			c.Evidence = append(c.Evidence, "verify: FAIL"+detailSuffix(c.VerifyDetail))
		default:
			c.Evidence = append(c.Evidence, "verify: not run")
		}
		if c.Setup != "" && c.Setup != SetupAbsent {
			c.Evidence = append(c.Evidence, "worktree setup hook: "+c.Setup)
		}
		if len(c.Conflicts) > 0 {
			c.Evidence = append(c.Evidence, "conflicts: "+strings.Join(c.Conflicts, ", "))
		}
		if c.ApplyDetail != "" {
			c.Evidence = append(c.Evidence, "apply: "+c.ApplyDetail)
		}
		cost := ""
		if c.CostUSD != nil {
			cost = fmt.Sprintf(" cost=$%.4f", *c.CostUSD)
		}
		c.Evidence = append(c.Evidence, fmt.Sprintf("tokens: in=%d out=%d total=%d turns=%d%s", c.TokensIn, c.TokensOut, c.TotalTokens(), c.Turns, cost))

		score := 0
		if c.OK {
			score += 10
		}
		switch c.Verify {
		case VerifyPass:
			score += 50
		case VerifyFail:
			score -= 50
		}
		if c.HasDiffstat {
			score -= c.DiffFiles
		}
		c.Score = score

		if eligible(c) && (lowestTokens < 0 || c.TotalTokens() < lowestTokens) {
			lowestTokens = c.TotalTokens()
		}
	}

	var best *CandidateReport
	for i := range report.Candidates {
		c := &report.Candidates[i]
		if !eligible(c) {
			continue
		}
		if c.TotalTokens() == lowestTokens {
			c.Evidence = append(c.Evidence, "lowest total tokens among eligible candidates")
		}
		if best == nil || better(c, best) {
			best = c
		}
	}
	if best == nil {
		report.RecommendationReasons = []string{
			"no eligible candidate: every attempt failed, has no branch, or would conflict — fix and re-run; Reflect will not auto-merge",
		}
		return
	}
	report.RecommendedAttempt = best.Attempt
	report.RecommendationReasons = []string{
		fmt.Sprintf("candidate #%d recommended: score %d (verify=%s, diff=%d file(s), total tokens=%d)",
			best.Attempt, best.Score, best.Verify, best.DiffFiles, best.TotalTokens()),
		"heuristic only — a human must pick the winner (HumanRequired)",
	}
}

func detailSuffix(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return " (" + strings.TrimSpace(s) + ")"
}

func eligible(c *CandidateReport) bool {
	// Conflicts make a candidate ineligible (it cannot be applied cleanly).
	// A merely "blocked" plan for other reasons (uncommitted worktree work,
	// dirty main checkout) stays recommendable — the evidence says why the
	// apply step needs a human first — because inspecting/committing that
	// worktree is exactly the human's job in best-of-N.
	return c.OK && c.Branch != "" && len(c.Conflicts) == 0
}

func better(a, b *CandidateReport) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.TotalTokens() != b.TotalTokens() {
		return a.TotalTokens() < b.TotalTokens()
	}
	if a.DiffFiles != b.DiffFiles {
		return a.DiffFiles < b.DiffFiles
	}
	return a.Attempt < b.Attempt
}

// FormatCompareReport renders a CompareReport deterministically (no colour,
// no timestamps) so it can be golden-tested and diffed.
func FormatCompareReport(r CompareReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "=== fan-out comparison (base: %s, worktrees kept for inspection) ===\n", r.Base)
	for _, c := range r.Candidates {
		status := "failed"
		if c.OK {
			status = "ok"
		}
		rec := ""
		if r.RecommendedAttempt != 0 && c.Attempt == r.RecommendedAttempt {
			rec = " [recommended]"
		}
		errSuffix := ""
		if !c.OK && c.Error != "" {
			errSuffix = " — " + c.Error
		}
		fmt.Fprintf(&b, "\n#%d %s%s%s\n", c.Attempt, status, rec, errSuffix)
		fmt.Fprintf(&b, "  branch:    %s\n", orDash(c.Branch))
		fmt.Fprintf(&b, "  worktree:  %s\n", orDash(c.Worktree))
		diff := c.Diffstat
		if diff == "" {
			diff = "-"
		}
		fmt.Fprintf(&b, "  diffstat:  %s\n", diff)
		verify := c.Verify
		if verify == "" {
			verify = VerifyNotRun
		}
		if c.VerifyDetail != "" {
			verify += " (" + c.VerifyDetail + ")"
		}
		fmt.Fprintf(&b, "  verify:    %s\n", verify)
		fmt.Fprintf(&b, "  tokens:    in=%d out=%d turns=%d\n", c.TokensIn, c.TokensOut, c.Turns)
		if c.Duration != "" {
			fmt.Fprintf(&b, "  duration:  %s\n", c.Duration)
		}
		if len(c.Conflicts) > 0 {
			fmt.Fprintf(&b, "  conflicts: %s\n", strings.Join(c.Conflicts, ", "))
		}
		if c.ApplyMethod != "" && c.ApplyMethod != ApplyNone {
			fmt.Fprintf(&b, "  apply:     %s (%s)\n", c.ApplyMethod, orDash(c.ApplyDetail))
		}
		for _, ev := range c.Evidence {
			fmt.Fprintf(&b, "  evidence:  %s\n", ev)
		}
	}
	b.WriteString("\nRecommendation: ")
	if r.RecommendedAttempt != 0 {
		fmt.Fprintf(&b, "#%d\n", r.RecommendedAttempt)
	} else {
		b.WriteString("none\n")
	}
	for _, reason := range r.RecommendationReasons {
		fmt.Fprintf(&b, "  - %s\n", reason)
	}
	b.WriteString("Human required: Reflect never auto-merges. Pick a winner, then apply it with " +
		"--fanout-apply-branch <branch> (fast-forward/cherry-pick only; conflicts block) or the printed git commands.\n")
	return b.String()
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// SortedCandidateAttempts is a tiny helper kept for callers that need a
// stable attempt order after map-based collection.
func SortedCandidateAttempts(cs []CandidateReport) []int {
	out := make([]int, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Attempt)
	}
	sort.Ints(out)
	return out
}
