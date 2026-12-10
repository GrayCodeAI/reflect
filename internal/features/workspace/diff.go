package workspace

import "strings"

// GitOutputFunc is the narrow git boundary used by DiffReport.
type GitOutputFunc func(args ...string) (string, error)

// DiffReport returns the current working-tree diff, falling back to the index
// when there are no unstaged changes. An empty report means no changes exist.
func DiffReport() (string, error) {
	return DiffReportWith(GitOutput)
}

// DiffReportWith makes diff selection and truncation independently testable.
func DiffReportWith(git GitOutputFunc) (string, error) {
	if git == nil {
		return "", errGitRunnerRequired{}
	}
	stat, statErr := git("diff", "--stat")
	diff, diffErr := git("diff")
	if statErr != nil {
		return "", statErr
	}
	if diffErr != nil {
		return "", diffErr
	}
	if strings.TrimSpace(diff) == "" {
		stat, statErr = git("diff", "--cached", "--stat")
		diff, diffErr = git("diff", "--cached")
	}
	if statErr != nil {
		return "", statErr
	}
	if diffErr != nil {
		return "", diffErr
	}
	if strings.TrimSpace(diff) == "" {
		return "", nil
	}
	output := stat + "\n\n" + diff
	if len(output) > 10000 {
		return stat + "\n\n(diff too large, showing stat only)", nil
	}
	return output, nil
}

// DiffForBase returns a diff against a named base (P1-4):
//
//	""        working tree vs index/HEAD (DiffReport behavior)
//	"head"    working tree vs HEAD (staged + unstaged)
//	"staged"  index vs HEAD (--cached)
//	"checkpoint" is NOT handled here — the hunk tracker owns agent baselines;
//	             cmd maps it to tracker hunks and never reaches this func.
//	anything else is treated as an explicit revision after validation by
//	             NormalizeDiffBase (characters only; never a flag).
func DiffForBase(base string) (string, error) {
	return DiffForBaseWith(GitOutput, base)
}

// NormalizeDiffBase validates a user-supplied diff base and returns the git
// diff arguments for it. ok=false means the base is invalid for /diff.
func NormalizeDiffBase(base string) (args []string, ok bool) {
	base = strings.TrimSpace(base)
	switch strings.ToLower(base) {
	case "":
		return nil, true // caller uses DiffReport
	case "head":
		return []string{"diff", "--no-color", "HEAD"}, true
	case "staged", "cached", "index":
		return []string{"diff", "--no-color", "--cached"}, true
	}
	// Explicit revision: allow ref-ish characters only, never a leading dash
	// (which git would parse as a flag) and never shell metacharacters.
	if strings.HasPrefix(base, "-") {
		return nil, false
	}
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '/' || r == '-' || r == '~' || r == '^':
		default:
			return nil, false
		}
	}
	return []string{"diff", "--no-color", base}, true
}

// DiffForBaseWith makes base selection independently testable.
func DiffForBaseWith(git GitOutputFunc, base string) (string, error) {
	if git == nil {
		return "", errGitRunnerRequired{}
	}
	args, ok := NormalizeDiffBase(base)
	if !ok {
		return "", &errInvalidDiffBase{base}
	}
	if args == nil {
		return DiffReportWith(git)
	}
	statArgs := append(append([]string{}, args[:1]...), "--stat")
	statArgs = append(statArgs, args[1:]...)
	stat, err := git(statArgs...)
	if err != nil {
		return "", err
	}
	diff, err := git(args...)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(diff) == "" {
		return "", nil
	}
	output := stat + "\n\n" + diff
	if len(output) > 10000 {
		return stat + "\n\n(diff too large, showing stat only)", nil
	}
	return output, nil
}

type errInvalidDiffBase struct{ base string }

func (e *errInvalidDiffBase) Error() string {
	return "invalid diff base \"" + e.base + "\" (use head, staged, checkpoint, or a revision)"
}

type errGitRunnerRequired struct{}

func (errGitRunnerRequired) Error() string { return "git runner is required" }
