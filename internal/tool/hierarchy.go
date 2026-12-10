package tool

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/config"
)

// Instruction-hierarchy delivery (P1-3 + follow-up triggers): after a
// successful tool access, applicable paths-scoped rules and subtree
// AGENTS.md instructions for the accessed path(s) are appended to the tool
// result — the one model-visible channel every tool already has. Delivery
// is deduped per session per instruction file through
// ToolContext.HierarchyClaim (supplied by
// engine.ToolService.claimHierarchyInstruction); with no claim func wired
// (direct tool calls, unit tests) every access emits. The appended text is
// bounded by config.FormatLoadedInstructions with
// config.DefaultHierarchyBudgetBytes, aggregated across all accessed paths
// of one call, so one result never carries more than that budget of
// hierarchy text. External @import targets are approved through the
// session's AskUserFn; with no AskUserFn wired the import is denied
// (fail-closed) and skipped with a warning marker by the config loader.
// Failures here must never fail the triggering tool itself.
//
// Trigger policy per tool (see docs/plans/top20-followup-hierarchy-triggers.md
// and docs/plans/top20-improve-batch-d.md):
//   - Read: successful text returns only; binary/image never reach here.
//   - Grep: files with at least one match (binary files are skipped during
//     the scan and never match, so they never trigger).
//   - Glob: matched paths whose bounded probe reads as text (Glob does not
//     open files for its result, so the probe exists only for this check).
//   - Write/Edit/MultiEdit/StructuredEdit: after a successful mutation of
//     text content. Error and no-op results return before this hook, so
//     claims are never consumed by failed accesses.
//   - Patch: after a successful multi-file apply, aggregated over every
//     written file whose bounded probe reads as text (binary results and
//     deleted paths never trigger); error returns never reach the hook.
//   - SmartCreate: after a successful create of non-binary content
//     (same guard as StructuredEdit); error returns (already exists,
//     template failure, outside-root) never reach the hook.
//   - LS: listed regular-file entries (directories and ignored entries
//     excluded) whose bounded probe reads as text; an empty listing never
//     triggers.
//   - SmartRead: successful text returns only. The full-read path already
//     rejects binary files with an error; the range path does not, so it
//     is gated by the same bounded probe.
//   - CodeSearch: result paths (post language-filter) whose returned
//     snippet reads as text.
//   - Outline: files whose outline succeeded as text. Outline embeds
//     per-file failures as "error: ..." text instead of returning them, so
//     those results (and binary probes) never trigger.
func appendHierarchyInstructions(ctx context.Context, accessedAbs, out string) string {
	return appendHierarchyInstructionsForPaths(ctx, []string{accessedAbs}, out)
}

// maxHierarchyTriggerPaths bounds how many distinct accessed paths one
// Grep/Glob result may consult for hierarchy delivery. HierarchyForPath
// re-reads rule/instruction files per path, so an unbounded Glob over a
// large tree would otherwise do unbounded redundant work. Paths past the
// cap simply do not trigger delivery on this call; a later narrower
// Grep/Glob or a Read of the file still can.
const maxHierarchyTriggerPaths = 64

// hierarchyBinaryProbeBytes bounds the Glob trigger probe; it mirrors the
// probe size IsBinaryContent inspects.
const hierarchyBinaryProbeBytes = 8 << 10

// appendHierarchyInstructionsForPaths appends the not-yet-claimed hierarchy
// instructions applicable to any of accessed to out, formatted once under
// the shared budget. Instruction files are deduped within the call as well
// as across the session, so a file applicable to several accessed paths
// appears exactly once.
func appendHierarchyInstructionsForPaths(ctx context.Context, accessed []string, out string) string {
	kept := claimedHierarchyInstructions(ctx, accessed)
	if len(kept) == 0 {
		return out
	}
	return out + "\n\n" + config.FormatLoadedInstructions(kept, config.DefaultHierarchyBudgetBytes)
}

// claimedHierarchyInstructions collects the hierarchy files applicable to
// the accessed paths (in first-seen path order) that pass the per-session
// claim. It never fails: no tool context, no working directory, capped
// path counts, and unreadable instruction files all degrade to "append
// nothing" rather than failing the triggering tool.
func claimedHierarchyInstructions(ctx context.Context, accessed []string) []config.LoadedInstruction {
	tc := GetToolContext(ctx)
	if tc == nil {
		return nil
	}
	wd := tc.WorkingDir
	if wd == "" {
		wd, _ = os.Getwd()
	}
	if wd == "" {
		return nil
	}
	approver := hierarchyImportApprover(tc)
	seenAccessed := make(map[string]bool, len(accessed))
	seenFiles := make(map[string]bool)
	var kept []config.LoadedInstruction
	distinct := 0
	for _, path := range accessed {
		if path == "" {
			continue
		}
		key := filepath.Clean(path)
		if seenAccessed[key] {
			continue
		}
		seenAccessed[key] = true
		distinct++
		if distinct > maxHierarchyTriggerPaths {
			break
		}
		res := config.HierarchyForPath(wd, path, config.HierarchyOptions{ApproveExternalImport: approver})
		for _, f := range res.Files {
			if seenFiles[f.Path] {
				continue
			}
			seenFiles[f.Path] = true
			if tc.HierarchyClaim == nil || tc.HierarchyClaim(f.Path) {
				kept = append(kept, f)
			}
		}
	}
	return kept
}

// hierarchyImportApprover wires the session AskUserFn as the approver for
// instruction @imports resolving outside the project. Nil AskUserFn means
// deny (fail-closed).
func hierarchyImportApprover(tc *ToolContext) func(absPath string) bool {
	if tc == nil || tc.AskUserFn == nil {
		return nil
	}
	ask := tc.AskUserFn
	return func(absPath string) bool {
		answer, err := ask(fmt.Sprintf("Allow instruction file import from outside the project: %s? (yes/no)", absPath))
		if err != nil {
			return false
		}
		answer = strings.ToLower(strings.TrimSpace(answer))
		return strings.HasPrefix(answer, "y")
	}
}

// pathLooksBinary reports whether the bounded probe of path reads as binary
// under IsBinaryContent. Any stat/open/read failure counts as binary here:
// this only gates hierarchy delivery, never the triggering tool's result,
// so failing closed (no trigger) is the safe degradation.
func pathLooksBinary(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return true
	}
	data, err := io.ReadAll(io.LimitReader(f, hierarchyBinaryProbeBytes))
	if err != nil {
		return true
	}
	return IsBinaryContent(data)
}
