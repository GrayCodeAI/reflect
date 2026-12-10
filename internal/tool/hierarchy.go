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
// is deduped per session per instruction file and bounded by a
// session-total byte budget through ToolContext.HierarchyClaim (supplied
// by engine.ToolService); with no claimer wired (direct tool calls, unit
// tests) every access emits under the per-call cap only. Candidates are
// collected first, then claimed against the session budget, formatted
// once under the shared per-call budget
// (config.DefaultHierarchyBudgetBytes, aggregated across all accessed
// paths of one call, so one result never carries more than that budget of
// hierarchy text), and finally settled with the formatter-reported
// delivered bytes per file — so a file truncated away by the per-call cap
// (0 bytes delivered) does not burn its claim, and the session consumes
// exactly the delivered block bytes (see
// docs/plans/top20-improve4-batch-d.md for the exact claim rule). External
// @import targets are approved through the session's AskUserFn; with no
// AskUserFn wired the import is denied (fail-closed) and skipped with a
// warning marker by the config loader. Failures here must never fail the
// triggering tool itself.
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

// appendHierarchyInstructionsForPaths appends the not-yet-delivered
// hierarchy instructions applicable to any of accessed to out, formatted
// once under the shared budget. Instruction files are deduped within the
// call as well as across the session, so a file applicable to several
// accessed paths appears exactly once.
//
// Flow: collect candidates (no claim yet), reserve session budget per
// candidate through the claimer, format under
// min(per-call budget, reserved session bytes), then settle every
// reservation with the formatter-reported delivered bytes. Settling is
// unconditional once a reservation exists — even a fully truncated-away
// file (0 delivered) is settled so its reservation is released and its
// claim survives to a later call.
func appendHierarchyInstructionsForPaths(ctx context.Context, accessed []string, out string) string {
	// Budget peek: when the session hierarchy budget is exhausted,
	// skip candidate collection entirely (per-path file probes whose
	// claims would all refuse anyway). Only a claimer implementing the
	// optional HierarchyBudgetPeeker can trigger this, and only at 0
	// remaining; nil/non-peeker claimers proceed exactly as before.
	if tc := GetToolContext(ctx); tc != nil && tc.HierarchyClaim != nil {
		if peeker, ok := tc.HierarchyClaim.(HierarchyBudgetPeeker); ok {
			if _, _, remaining, _ := peeker.HierarchyBudgetStatus(); remaining <= 0 {
				return out
			}
		}
	}
	candidates := collectHierarchyCandidates(ctx, accessed)
	if len(candidates) == 0 {
		return out
	}
	// collectHierarchyCandidates only returns files when a ToolContext
	// is present, so tc is non-nil here.
	tc := GetToolContext(ctx)
	claimer := tc.HierarchyClaim
	budget := config.DefaultHierarchyBudgetBytes
	kept := candidates
	var reserved []string
	if claimer != nil {
		kept = nil
		allowedSum := 0
		for _, f := range candidates {
			allowed, ok := claimer.ClaimHierarchyInstruction(f.Path, config.HierarchyBlockBytes(f))
			if !ok || allowed <= 0 {
				continue
			}
			kept = append(kept, f)
			reserved = append(reserved, f.Path)
			allowedSum += allowed
		}
		if len(kept) == 0 {
			return out
		}
		// The formatter counts one separator byte between blocks toward
		// its budget, so the session-reserved budget is translated by
		// len(kept)-1: a fully reserved set then formats in full, and a
		// session-capped last file delivers exactly its allowed bytes.
		if sessionBudget := allowedSum + len(kept) - 1; sessionBudget < budget {
			budget = sessionBudget
		}
	}
	formatted := config.FormatLoadedInstructionsWithReport(kept, budget)
	if claimer != nil {
		for i, path := range reserved {
			delivered := 0
			if i < len(formatted.Delivered) {
				delivered = formatted.Delivered[i].DeliveredBytes
			}
			claimer.SettleHierarchyInstruction(path, delivered)
		}
	}
	if formatted.Text == "" {
		return out
	}
	return out + "\n\n" + formatted.Text
}

// collectHierarchyCandidates collects the hierarchy files applicable to
// the accessed paths in first-seen order, deduped within the call. It
// never fails: no tool context, no working directory, capped path counts,
// and unreadable instruction files all degrade to "append nothing" rather
// than failing the triggering tool. Per-session claiming happens in
// appendHierarchyInstructionsForPaths, after collection.
func collectHierarchyCandidates(ctx context.Context, accessed []string) []config.LoadedInstruction {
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
			kept = append(kept, f)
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
