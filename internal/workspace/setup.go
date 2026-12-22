package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/toolsafety"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

// SetupHookRelPath is the worktree setup hook (P1-6/G16), modelled on
// Cursor's worktree setup script: a repo-committed shell script run in each
// freshly created fan-out/mission worktree (copy env, install deps, ...).
//
// Discovery order: <worktree>/.reflect/worktree.setup.sh (checked in with
// the branch), else <sourceRepo>/.reflect/worktree.setup.sh (a script the
// user keeps uncommitted in their main checkout). A settings key was
// considered and rejected: the file travels with the repo and is visible
// to anyone inspecting the worktree.
const SetupHookRelPath = ".reflect/worktree.setup.sh"

// DefaultSetupTimeout bounds the hook when neither SetupOptions.Timeout nor
// REFLECT_WORKTREE_SETUP_TIMEOUT says otherwise.
const DefaultSetupTimeout = 2 * time.Minute

// SetupOptions tunes RunWorktreeSetupHook.
type SetupOptions struct {
	// Timeout bounds execution. Zero = env REFLECT_WORKTREE_SETUP_TIMEOUT
	// (Go duration or bare seconds) else DefaultSetupTimeout.
	Timeout time.Duration
}

// SetupOutcome values for SetupResult.Outcome.
const (
	SetupRan     = "ran"
	SetupFailed  = "failed"  // ran, non-zero exit or timeout
	SetupSkipped = "skipped" // reserved: hook present but disabled by caller policy
	SetupAbsent  = "absent"  // no hook file found
	SetupBlocked = "blocked" // repository not trusted, or hook path escapes its root via symlink etc.
)

// SetupResult reports one hook attempt. Failure is data, not an error:
// callers warn + continue so a broken setup script never kills a run.
type SetupResult struct {
	Outcome  string `json:"outcome"`
	Script   string `json:"script,omitempty"`
	Worktree string `json:"worktree"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output,omitempty"` // combined stdout+stderr tail
	Duration string `json:"duration,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

func (r SetupResult) Failed() bool { return r.Outcome == SetupFailed || r.Outcome == SetupBlocked }

func setupTimeout(opt time.Duration) time.Duration {
	if opt > 0 {
		return opt
	}
	if v := strings.TrimSpace(os.Getenv("REFLECT_WORKTREE_SETUP_TIMEOUT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return DefaultSetupTimeout
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RunWorktreeSetupHook runs the setup hook (if any) inside worktreePath via
// a LocalWorkspace rooted there. sourceRoot is the main checkout used for
// fallback discovery ("" allowed). The returned error is reserved for
// internal failures (bad worktree); hook failure/timeout/blocked are
// reported in the result so callers can warn + continue per the plan.
func RunWorktreeSetupHook(ctx context.Context, sourceRoot, worktreePath string, opts SetupOptions) (SetupResult, error) {
	res := SetupResult{Outcome: SetupAbsent, Worktree: worktreePath, ExitCode: -1}
	wtAbs, err := guardedAbs(worktreePath)
	if err != nil {
		return res, err
	}
	res.Worktree = wtAbs

	// Discovery: worktree first, then source repo.
	type cand struct{ base, script string }
	var candidates []cand
	candidates = append(candidates, cand{wtAbs, filepath.Join(wtAbs, SetupHookRelPath)})
	if sourceRoot != "" {
		if srcAbs, err := guardedAbs(sourceRoot); err == nil && srcAbs != wtAbs {
			candidates = append(candidates, cand{srcAbs, filepath.Join(srcAbs, SetupHookRelPath)})
		}
	}
	var chosen *cand
	for i := range candidates {
		if _, err := os.Lstat(candidates[i].script); err == nil {
			chosen = &candidates[i]
			break
		}
	}
	if chosen == nil {
		return res, nil
	}
	// The script is repository content, so it needs the same folder trust as
	// project hooks. A worktree is as trusted as the repository it came from.
	trustRoot := sourceRoot
	if trustRoot == "" {
		trustRoot = wtAbs
	}
	if err := trust.AllowProjectAutomation(trustRoot); err != nil {
		res.Outcome = SetupBlocked
		res.Script = chosen.script
		res.Detail = err.Error()
		return res, nil
	}
	// The hook must live inside its discovery root: a symlinked .reflect
	// dir pointing outside the repo is blocked, never executed.
	canon, err := guardedAbs(chosen.script)
	if err != nil {
		res.Outcome = SetupBlocked
		res.Detail = err.Error()
		return res, nil
	}
	if !sameOrWithin(canon, chosen.base) {
		res.Outcome = SetupBlocked
		res.Script = canon
		res.Detail = fmt.Sprintf("setup hook %s escapes %s via symlink", chosen.script, chosen.base)
		return res, nil
	}
	if info, err := os.Stat(canon); err != nil || !info.Mode().IsRegular() {
		res.Outcome = SetupBlocked
		res.Script = canon
		res.Detail = "setup hook is not a regular file"
		return res, nil
	}
	res.Script = canon

	ws, err := NewLocalAt(wtAbs)
	if err != nil {
		return res, err
	}
	defer func() { _ = ws.Close() }()

	start := time.Now()
	execRes, execErr := ws.Exec(ctx, "bash "+shellQuote(canon), ExecOptions{
		Timeout: setupTimeout(opts.Timeout),
		Env: map[string]string{
			"REFLECT_WORKTREE":    wtAbs,
			"REFLECT_SOURCE_REPO": chosen.base,
		},
	})
	res.Duration = time.Since(start).Round(time.Millisecond).String()
	res.ExitCode = execRes.ExitCode
	out := execRes.Stdout
	if execRes.Stderr != "" {
		if out != "" {
			out += "\n"
		}
		out += execRes.Stderr
	}
	if len(out) > 8192 {
		out = toolsafety.TruncateTailToUTF8Boundary(out, 8192)
	}
	res.Output = strings.TrimSpace(out)
	switch {
	case execErr != nil:
		res.Outcome = SetupFailed
		res.Detail = execErr.Error()
	case execRes.ExitCode != 0:
		res.Outcome = SetupFailed
		res.Detail = fmt.Sprintf("setup hook exited %d", execRes.ExitCode)
	default:
		res.Outcome = SetupRan
	}
	return res, nil
}
