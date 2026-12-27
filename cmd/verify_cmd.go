package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/governance"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
	"github.com/GrayCodeAI/reflect/internal/testrunner"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
	"github.com/spf13/cobra"
)

// verifyCmd runs local self-verification: integrity of the security event log
// and validity of the managed governance policy, if one is installed.
var verifyCmd = &cobra.Command{
	Use:   "verify",
	Short: "Check local integrity and run project checks",
	Long: `Run reflect's self-verification checks without a model:
  1. The tamper-evident security event log hash chain is intact.
  2. The managed governance policy (if installed) parses and validates.
  3. Project checks discovered in this directory run locally. Only run
     this in a workspace whose code you trust.

A failed integrity check prevents project commands from running.
Exits non-zero on failure. An empty workspace reports project checks skipped.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, stop := interruptible(cmd.Context())
		defer stop()
		ok := true
		start := time.Now()
		// Themed markers (padded to a fixed width so colorized output keeps
		// its column alignment; plain when piped via ShouldColor).
		okMark := auditTint("[OK]   ", doneGreen)
		failMark := auditTint("[FAIL] ", errorCoral)
		skipMark := auditTint("[SKIP] ", textMuted)

		// 1. Security event log chain integrity.
		dir := securitylog.DefaultDir()
		count, err := securitylog.Verify(dir)
		if err != nil {
			ok = false
			cmd.Printf("%ssecurity event log: %v\n", failMark, err)
		} else {
			cmd.Printf("%ssecurity event log: %d entries verified (%s)\n", okMark, count, dir)
		}

		// 2. Managed governance policy validity (only when installed).
		policyPath := governance.ManagedPolicyPath()
		if _, statErr := os.Stat(policyPath); os.IsNotExist(statErr) {
			cmd.Printf("%sgovernance policy: not installed (%s)\n", skipMark, policyPath)
		} else if statErr != nil {
			ok = false
			cmd.Printf("%sgovernance policy: %v\n", failMark, statErr)
		} else if _, err := governance.LoadLayer("policy", policyPath); err != nil {
			ok = false
			cmd.Printf("%sgovernance policy: %v\n", failMark, err)
		} else {
			cmd.Printf("%sgovernance policy: valid (%s)\n", okMark, policyPath)
		}

		// 3. Project test/verify checks discovered from the workspace.
		// Running them can be slow (actual test/verify commands), so show a
		// TTY-only animated indicator while they execute; the structured
		// [OK]/[FAIL] results are printed only after the animation clears.
		if !ok {
			return fmt.Errorf("verification failed before project checks")
		}
		checks, detectErr := testrunner.Detect(".")
		if detectErr != nil {
			return fmt.Errorf("discover project checks: %w", detectErr)
		}
		if len(checks) == 0 {
			cmd.Printf("%sproject checks: no runners discovered, nothing ran\n", skipMark)
		} else if trust := engine.ProjectTrust(""); trust.Blocked {
			return fmt.Errorf("project checks require trust. Review the workspace before using reflect trust add %q", trust.Path)
		}
		var prog *CLIProgress
		if len(checks) > 0 && stdoutIsTerminal() {
			prog = NewCLIProgress("Verify", []string{fmt.Sprintf("Running %d project checks", len(checks))})
			defer prog.Abort()
			prog.StartStep(0)
		}
		results := checkWorkspace(ctx, checks)
		if prog != nil {
			prog.CompleteStep(0)
			prog.Done()
		}
		for _, c := range results {
			if c.Err != nil {
				ok = false
				cmd.Printf("%s%s: %v\n", failMark, c.Name, c.Err)
				continue
			}
			cmd.Printf("%s%s: %s\n", okMark, c.Name, c.Detail)
		}

		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if !ok {
			return fmt.Errorf("verification failed — see messages above")
		}
		summary := "verification passed"
		if len(checks) == 0 {
			summary = "integrity verification passed"
		}
		cmd.Println(auditTint(summary, doneGreen) + auditTint(" in "+time.Since(start).Round(time.Millisecond).String(), textMuted))
		return nil
	},
}

// workspaceCheckResult is one discovered test/verify check's outcome.
type workspaceCheckResult struct {
	Name   string
	Detail string
	Err    error
}

// checkWorkspace shares cancellation, bounded capture and secret removal with
// the agent loop. Standalone verification never asks a model to fix failures.
func checkWorkspace(ctx context.Context, checks []testrunner.Check) []workspaceCheckResult {
	var results []workspaceCheckResult
	for _, c := range checks {
		if ctx.Err() != nil {
			break
		}
		r := verifyloop.RunCheck(ctx, ".", c, verifyloop.MaxPerCheckTimeoutCeiling, verifyloop.DefaultExec)
		row := workspaceCheckResult{Name: c.Name, Detail: fmt.Sprintf("%s exited %d (%s)", r.Command, r.ExitCode, r.Duration)}
		if s := r.Summary; s != nil {
			unit := s.Unit
			if unit == "" {
				unit = "tests"
			}
			row.Detail += fmt.Sprintf(", %d/%d %s passed (%d failed, %d skipped)", s.Passed, s.Total, unit, s.Failed, s.Skipped)
		}
		if !r.Passed {
			row.Err = errors.New(strings.TrimSpace(strings.Join([]string{row.Detail, r.Error, r.Output}, "\n")))
		}
		results = append(results, row)
	}
	return results
}

func init() {
	rootCmd.AddCommand(verifyCmd)
}
