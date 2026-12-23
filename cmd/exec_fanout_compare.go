package cmd

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/workspace"
)

// --- Best-of-N compare/apply wiring (P1-6/G16) -----------------------------
// The ranking, diffstat/conflict collection, and ff/cherry-pick-only apply
// live in internal/workspace; this file only adapts fanoutAttempt <->
// workspace.Candidate and drives the LocalWorkspace verify pass.

// runFanoutSetupHook executes .reflect/worktree.setup.sh (if present) in a
// freshly created fan-out worktree. Failure warns and continues — a broken
// setup script must never kill the run (plan decision).
func runFanoutSetupHook(sourceRepo, wtPath string) workspace.SetupResult {
	res, err := workspace.RunWorktreeSetupHook(context.Background(), sourceRepo, wtPath, workspace.SetupOptions{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: worktree setup hook: %v (continuing)\n", err)
		res.Outcome = workspace.SetupFailed
		return res
	}
	switch res.Outcome {
	case workspace.SetupRan:
		fmt.Fprintf(os.Stderr, "worktree setup hook ran (%s) in %s\n", res.Script, res.Duration)
	case workspace.SetupFailed, workspace.SetupBlocked:
		fmt.Fprintf(os.Stderr, "warning: worktree setup hook %s: %s (continuing)\n", res.Outcome, res.Detail)
		if res.Output != "" {
			fmt.Fprintf(os.Stderr, "--- setup hook output ---\n%s\n--- end setup hook output ---\n", res.Output)
		}
	}
	return res
}

func fanoutCandidates(attempts []fanoutAttempt) []workspace.Candidate {
	out := make([]workspace.Candidate, 0, len(attempts))
	for _, a := range attempts {
		out = append(out, workspace.Candidate{
			Attempt: a.Attempt, Branch: a.Branch, Worktree: a.Worktree, OK: a.OK,
			Error: a.Error, TokensIn: a.TokensIn, TokensOut: a.TokensOut, CostUSD: a.CostUSD,
			Turns: a.TurnsTaken, Duration: a.Duration, Model: a.Model, Setup: a.Setup,
		})
	}
	return out
}

// buildFanoutCompare collects diffstat + apply-plan evidence per candidate,
// optionally runs the verify command in each candidate worktree through the
// Workspace seam (LocalWorkspace for the default shell; other shell
// providers honestly report "not run"), then ranks with evidence.
func buildFanoutCompare(ctx context.Context, repoDir, base string, attempts []fanoutAttempt, verifyCmd string) workspace.CompareReport {
	plan, _ := activeHarnessPlan()
	report := workspace.CompareReport{Base: base}
	for _, c := range fanoutCandidates(attempts) {
		cr := workspace.CollectCandidate(ctx, repoDir, base, c)
		if verifyCmd != "" && c.Worktree != "" && c.Branch != "" {
			runFanoutVerify(ctx, plan, c.Worktree, verifyCmd, &cr)
		}
		report.Candidates = append(report.Candidates, cr)
	}
	workspace.Recommend(&report)
	return report
}

// runFanoutVerify runs verifyCmd inside the candidate worktree via
// profileWorkspace (the harness-profile → Workspace seam). When the active
// shell has no Workspace impl in v1, verify stays "not run" with the reason
// recorded as evidence instead of silently claiming a result.
func runFanoutVerify(ctx context.Context, plan profile.Plan, wtPath, verifyCmd string, cr *workspace.CandidateReport) {
	ws, err := profileWorkspace(plan, wtPath)
	if err != nil {
		cr.Verify = workspace.VerifyNotRun
		cr.VerifyDetail = err.Error()
		return
	}
	defer func() { _ = ws.Close() }()
	res, execErr := ws.Exec(ctx, verifyCmd, workspace.ExecOptions{Timeout: 10 * time.Minute})
	switch {
	case execErr != nil:
		cr.Verify = workspace.VerifyFail
		cr.VerifyDetail = "verify exec: " + execErr.Error()
	case res.ExitCode == 0:
		cr.Verify = workspace.VerifyPass
		cr.VerifyDetail = "exit 0"
	default:
		cr.Verify = workspace.VerifyFail
		cr.VerifyDetail = fmt.Sprintf("exit %d", res.ExitCode)
	}
}

// printFanoutCompare renders the structured report plus the worktree
// cleanup hints the old plain-text report printed.
func printFanoutCompare(report workspace.CompareReport) {
	fmt.Fprint(os.Stderr, workspace.FormatCompareReport(report))
	fmt.Fprintln(os.Stderr, "\nRemove losers (worktrees are kept until you do):")
	for _, c := range report.Candidates {
		if c.Branch != "" {
			fmt.Fprintf(os.Stderr, "  git worktree remove --force %s && git branch -D %s\n", c.Worktree, c.Branch)
		}
	}
}

// applyFanoutBranchCmd is the --fanout-apply-branch path: one explicit
// human-picked branch, applied fast-forward/cherry-pick only. Conflicts
// surface as a blocked plan + ErrHumanRequired and mutate nothing.
func applyFanoutBranchCmd(repoDir, branch string) error {
	plan, err := workspace.ApplyCandidate(context.Background(), repoDir, branch)
	fmt.Fprintf(os.Stderr, "apply plan for %s: %s — %s\n", branch, plan.Method, plan.Reason)
	for _, c := range plan.Commands {
		fmt.Fprintf(os.Stderr, "  %s\n", c)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "applied %s (%s)\n", branch, plan.Method)
	return nil
}
