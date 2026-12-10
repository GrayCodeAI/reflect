package tool

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/config"
)

// appendHierarchyInstructions implements the P1-3 on-demand seam for Read:
// after a successful text read, it appends any paths-scoped rules and
// subtree AGENTS.md instructions applicable to the accessed path that have
// not yet been emitted this session (see ToolContext.HierarchyClaim).
// External @import targets are approved through the session's AskUserFn;
// with no AskUserFn wired the import is denied (fail-closed) and skipped
// with a warning marker by the config loader. Binary/image reads never
// reach this helper. Failures here must never fail the read itself.
func appendHierarchyInstructions(ctx context.Context, accessedAbs, out string) string {
	tc := GetToolContext(ctx)
	if tc == nil {
		return out
	}
	wd := tc.WorkingDir
	if wd == "" {
		wd, _ = os.Getwd()
	}
	if wd == "" {
		return out
	}
	var approver func(absPath string) bool
	if tc.AskUserFn != nil {
		ask := tc.AskUserFn
		approver = func(absPath string) bool {
			answer, err := ask(fmt.Sprintf("Allow instruction file import from outside the project: %s? (yes/no)", absPath))
			if err != nil {
				return false
			}
			answer = strings.ToLower(strings.TrimSpace(answer))
			return strings.HasPrefix(answer, "y")
		}
	}
	res := config.HierarchyForPath(wd, accessedAbs, config.HierarchyOptions{ApproveExternalImport: approver})
	if len(res.Files) == 0 {
		return out
	}
	var kept []config.LoadedInstruction
	for _, f := range res.Files {
		if tc.HierarchyClaim == nil || tc.HierarchyClaim(f.Path) {
			kept = append(kept, f)
		}
	}
	if len(kept) == 0 {
		return out
	}
	return out + "\n\n" + config.FormatLoadedInstructions(kept, config.DefaultHierarchyBudgetBytes)
}
