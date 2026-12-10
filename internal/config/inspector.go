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
	// excludePathScopedInstructions(LoadInstructionFilesFrom(cwd)).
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
	// appends at startup: unscoped .reflect/rules/*.md files.
	GlobalRules HierarchyResult
	// HierarchyRules lists every .reflect/rules/*.md file (unscoped
	// and scoped) in filename order, from the same loadRuleFiles
	// loader GlobalRules filters.
	HierarchyRules []RuleFileSummary
	// CrossAgent lists the cross-agent instruction files (CLAUDE.md,
	// GEMINI.md, ...) the startup prompt actually injects, from the
	// same loadCrossAgentInstructionRecords loader the prompt path
	// consumes via this inventory. Their bytes are NOT part of the
	// 32 KiB instruction total above (separate prompt-behaviour change;
	// see docs/plans/top20-improve2-batch-d.md). Truncated records
	// carry the 10 KiB cap honestly instead of hiding it.
	CrossAgent []CrossAgentInstruction
}

// LoadInstructionInventory builds the inventory for cwd using the same
// loader APIs as the prompt path (LoadInstructionFilesFrom +
// excludePathScopedInstructions + GlobalRules + loadRuleFiles), so the
// inspector and the prompt share a single classification of every file.
func LoadInstructionInventory(cwd string) InstructionInventory {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	all := LoadInstructionFilesFrom(cwd)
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

// FormatInstructionInventory renders an inventory for /context:
// startup-loaded instruction files (as actually injected), hierarchy
// rule files (unscoped = startup-loaded, scoped = on-demand with their
// `paths:` globs), cross-agent instruction files (loaded at startup,
// with any 10 KiB truncation marked), and deferred/scoped instruction
// files (the scoped primary marked as such).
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
			var flag string
			if r.Scoped {
				flag = "scoped, on-demand" + pathsFlagSuffix(r.Patterns)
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
			flags := []string{rec.Format, "startup-loaded"}
			if rec.Truncated {
				flags = append(flags, fmt.Sprintf("truncated (injected %d bytes)", rec.Injected))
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
