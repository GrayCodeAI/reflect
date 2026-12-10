package config

import (
	"fmt"
	"os"
	"strings"
)

// Instruction inventory for /context-style inspection. The inventory is
// built from exactly the loader calls the startup prompt makes
// (BuildDeferredContextWithDirs), so what the inspector claims is
// loaded is what was actually injected — and paths-scoped files are
// reported as deferred/on-demand instead of startup-loaded.

// RuleFileSummary describes one .reflect/rules/*.md file.
type RuleFileSummary struct {
	Path     string
	Bytes    int
	Patterns []string // `paths:` globs; empty when unscoped
	Scoped   bool
}

// InstructionInventory is a snapshot of how instruction + hierarchy
// rule files for cwd are delivered: at startup, or deferred/on-demand.
type InstructionInventory struct {
	// Startup is what the startup prompt actually injects:
	// excludePathScopedInstructions over the raw (uncapped) AGENTS
	// chain, after applyUnifiedInstructionBudget has shed overflow
	// across all startup sources. Dropped entries remain present with
	// Dropped set and empty Content.
	Startup []LoadedInstruction
	// Deferred holds the paths-scoped instruction files the startup
	// prompt excludes; they are delivered on demand via
	// HierarchyForPath when an accessed path matches their globs
	// (LoadedInstruction.Paths). The paths-scoped primary (if any) is
	// among them and identified by PrimaryPath.
	Deferred []LoadedInstruction
	// PrimaryPath is the instruction file the primary loader would
	// pick for cwd ("" when there is none).
	PrimaryPath string
	// PrimaryScoped reports whether PrimaryPath carries `paths:` and
	// is therefore deferred instead of startup-loaded.
	PrimaryScoped bool
	// GlobalRules is the same result BuildDeferredContextWithDirs
	// appends at startup: unscoped .reflect/rules/*.md files, with
	// Text re-rendered from the files surviving the unified 32 KiB
	// budget (dropped files are excluded from Text but remain in
	// Files with Dropped set).
	GlobalRules HierarchyResult
	// HierarchyRules lists every .reflect/rules/*.md file (unscoped
	// and scoped) in filename order, from the same loadRuleFiles
	// loader GlobalRules filters.
	HierarchyRules []RuleFileSummary
	// CrossAgent lists the cross-agent instruction files (CLAUDE.md,
	// GEMINI.md, ...) the startup prompt actually injects, from the
	// same loadCrossAgentInstructionRecords loader the prompt path
	// consumes via this inventory. Their included bytes are part of
	// the one unified 32 KiB instruction total shared with Startup
	// and GlobalRules (see docs/plans/top20-improve3-batch-b.md);
	// Truncated/Dropped records carry the per-file 10 KiB cap and any
	// unified-budget shedding honestly instead of hiding it.
	CrossAgent []CrossAgentInstruction
}

// LoadInstructionInventory builds the inventory for cwd using the same
// loader APIs as the prompt path (the raw AGENTS chain +
// excludePathScopedInstructions + GlobalRules + cross-agent records +
// loadRuleFiles), then applies the one unified 32 KiB budget across all
// startup-loaded sources, so the inspector and the prompt share a
// single classification of every file.
func LoadInstructionInventory(cwd string) InstructionInventory {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	// Raw chain: skipTotalCap because the unified budget below is the
	// one total for the startup prompt (and paths-scoped files, which
	// are deferred rather than startup-loaded, must not consume it).
	all := loadInstructionFiles(cwd, instructionLoadOptions{skipTotalCap: true})
	startup := excludePathScopedInstructions(all)

	var deferred []LoadedInstruction
	for _, f := range all {
		patterns, _, scoped := parsePathsFrontmatter(f.Content)
		if !scoped {
			continue
		}
		d := f
		d.Paths = append([]string(nil), patterns...)
		deferred = append(deferred, d)
	}

	inv := InstructionInventory{
		Startup:       startup,
		Deferred:      deferred,
		PrimaryPath:   primaryAgentsMDPath(cwd),
		PrimaryScoped: PrimaryAgentsMDPathScoped(cwd),
		GlobalRules:   GlobalRules(cwd, HierarchyOptions{}),
		CrossAgent:    loadCrossAgentInstructionRecords(cwd),
	}
	// One combined 32 KiB budget over every startup-loaded source.
	// Under budget this changes nothing (prompt bytes identical).
	applyUnifiedInstructionBudget(inv.Startup, inv.CrossAgent, inv.GlobalRules.Files)
	// Re-render the rules text from the survivors: the unified budget
	// has decided inclusion, so GlobalRules' own formatting budget
	// must not truncate again. The stale formatter-budget warning is
	// dropped with its marker; unified drops are warned instead.
	inv.GlobalRules.Text = formatHierarchyFiles(inv.GlobalRules.Files)
	warnings := inv.GlobalRules.Warnings[:0]
	for _, w := range inv.GlobalRules.Warnings {
		if w != "hierarchy budget exhausted; remaining instructions truncated" {
			warnings = append(warnings, w)
		}
	}
	for _, f := range inv.GlobalRules.Files {
		if f.Dropped {
			warnings = append(warnings, fmt.Sprintf("instruction file %s dropped by unified 32KiB total cap", f.Path))
		}
	}
	inv.GlobalRules.Warnings = warnings
	// Enrich startup rule sizes for display (GlobalRules leaves Bytes
	// unset); Text and file selection are untouched.
	for i := range inv.GlobalRules.Files {
		if size, ok := statSize(inv.GlobalRules.Files[i].Path); ok {
			inv.GlobalRules.Files[i].Bytes = size
		}
	}
	for _, r := range loadRuleFiles(hierarchyRoot(cwd, cwd)) {
		size, _ := statSize(r.path)
		inv.HierarchyRules = append(inv.HierarchyRules, RuleFileSummary{
			Path:     r.path,
			Bytes:    size,
			Patterns: append([]string(nil), r.patterns...),
			Scoped:   r.scoped,
		})
	}
	// Guarantee a scoped primary excluded for a reason other than
	// path-scoping in the startup load (defensive; normally it is
	// already in Deferred via the partition above) still gets its
	// deferred note.
	if inv.PrimaryScoped && inv.PrimaryPath != "" {
		found := false
		for _, d := range inv.Deferred {
			if sameAbsPath(d.Path, inv.PrimaryPath) {
				found = true
				break
			}
		}
		if !found {
			if f, ok := readInstructionFile(inv.PrimaryPath, false); ok {
				patterns, _, _ := parsePathsFrontmatter(f.Content)
				f.Paths = append([]string(nil), patterns...)
				inv.Deferred = append(inv.Deferred, f)
			}
		}
	}
	return inv
}

func statSize(path string) (int, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return 0, false
	}
	return int(info.Size()), true
}

// globalRuleFile returns the GlobalRules entry for path, if the file
// is an unscoped startup rule. Used to render final included bytes and
// dropped/truncated state under the unified budget.
func globalRuleFile(inv InstructionInventory, path string) (LoadedInstruction, bool) {
	for _, f := range inv.GlobalRules.Files {
		if sameAbsPath(f.Path, path) {
			return f, true
		}
	}
	return LoadedInstruction{}, false
}

// FormatInstructionInventory renders an inventory for /context:
// startup-loaded instruction files (as actually injected), hierarchy
// rule files (unscoped = startup-loaded, scoped = on-demand with their
// `paths:` globs), cross-agent instruction files (loaded at startup,
// with any per-file or unified-budget truncation/dropping marked with
// final included bytes), and deferred/scoped instruction files (the
// scoped primary marked as such).
func FormatInstructionInventory(inv InstructionInventory) string {
	if len(inv.Startup) == 0 && len(inv.Deferred) == 0 && len(inv.HierarchyRules) == 0 && len(inv.CrossAgent) == 0 {
		return "No instruction files loaded."
	}
	var sections []string

	startup := []string{fmt.Sprintf("Loaded instruction files (%d):", len(inv.Startup))}
	for _, f := range inv.Startup {
		startup = append(startup, instructionInspectorLine(f.Path, f.Bytes, loadedInstructionFlags(f)))
	}
	sections = append(sections, strings.Join(startup, "\n"))

	if len(inv.HierarchyRules) > 0 {
		lines := []string{fmt.Sprintf("Hierarchy rule files (%d):", len(inv.HierarchyRules))}
		for _, r := range inv.HierarchyRules {
			gf, hasGF := globalRuleFile(inv, r.Path)
			var flag string
			if r.Scoped {
				flag = "scoped, on-demand" + pathsFlagSuffix(r.Patterns)
			} else if hasGF && gf.Dropped {
				flag = fmt.Sprintf("unscoped, dropped: 32KiB total cap (included %d bytes)", len(gf.Content))
			} else if hasGF && gf.Truncated {
				flag = fmt.Sprintf("unscoped, startup-loaded, truncated (included %d bytes)", len(gf.Content))
			} else {
				flag = "unscoped, startup-loaded"
			}
			lines = append(lines, instructionInspectorLine(r.Path, r.Bytes, []string{flag}))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}

	if len(inv.CrossAgent) > 0 {
		lines := []string{fmt.Sprintf("Cross-agent instructions (loaded at startup): (%d)", len(inv.CrossAgent))}
		for _, rec := range inv.CrossAgent {
			var flags []string
			if rec.Dropped {
				flags = []string{rec.Format, fmt.Sprintf("dropped: 32KiB total cap (injected %d bytes)", rec.Injected)}
			} else {
				flags = []string{rec.Format, "startup-loaded"}
				if rec.Truncated {
					flags = append(flags, fmt.Sprintf("truncated (injected %d bytes)", rec.Injected))
				}
			}
			lines = append(lines, instructionInspectorLine(rec.Path, rec.Bytes, flags))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}

	if len(inv.Deferred) > 0 {
		lines := []string{fmt.Sprintf("Deferred / scoped instruction files (%d):", len(inv.Deferred))}
		for _, f := range inv.Deferred {
			kind := "scoped"
			if inv.PrimaryPath != "" && sameAbsPath(f.Path, inv.PrimaryPath) {
				kind = "scoped primary"
			}
			flags := []string{kind, "deferred/on-demand" + pathsFlagSuffix(f.Paths)}
			flags = append(flags, loadedInstructionFlags(f)...)
			lines = append(lines, instructionInspectorLine(f.Path, f.Bytes, flags))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}

	return strings.Join(sections, "\n\n")
}

// pathsFlagSuffix renders " (paths: a, b)" for a non-empty glob list.
func pathsFlagSuffix(patterns []string) string {
	if len(patterns) == 0 {
		return ""
	}
	return " (paths: " + strings.Join(patterns, ", ") + ")"
}
