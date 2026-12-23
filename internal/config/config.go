package config

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// LoadAgentsMD reads the merged project instructions (AGENTS.md/ZERO.md
// hierarchy plus the personal user file) from the current directory or
// parents. A single loaded file returns its bare content, as before.
func LoadAgentsMD() string {
	dir, _ := os.Getwd()
	return LoadAgentsMDFrom(dir)
}

// maxAgentsMDSize caps cross-agent instruction files (CLAUDE.md and
// friends), which are loaded separately from the AGENTS.md hierarchy.
const maxAgentsMDSize = 10 * 1024 // 10KB

// LoadAgentsMDFrom reads the merged instructions from start or its parents
// up to the nearest git root. See LoadInstructionFilesFrom for the full
// hierarchy, caps, and ordering.
func LoadAgentsMDFrom(start string) string {
	return mergedLegacyContent(LoadInstructionFilesFrom(start))
}

// GitContext returns git info for the system prompt.
func GitContext() string {
	var b strings.Builder
	if branch, err := gitCmd("rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		b.WriteString("Git branch: " + branch + "\n")
	}
	if user, err := gitCmd("config", "user.name"); err == nil {
		b.WriteString("Git user: " + user + "\n")
	}
	if defaultBranch, err := gitCmd("symbolic-ref", "refs/remotes/origin/HEAD", "--short"); err == nil {
		b.WriteString("Default branch: " + defaultBranch + "\n")
	}
	if log, err := gitCmd("log", "--oneline", "-5"); err == nil && log != "" {
		b.WriteString("Recent commits:\n" + log + "\n")
	}
	if status, err := gitCmd("status", "--porcelain"); err == nil && status != "" {
		lines := strings.Split(status, "\n")
		if len(lines) > 10 {
			lines = append(lines[:10], fmt.Sprintf("... and %d more", len(lines)-10))
		}
		b.WriteString("Modified files:\n" + strings.Join(lines, "\n") + "\n")
	}
	return b.String()
}

func gitCmd(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", args...).Output() // #nosec G204 -- fixed git executable
	return strings.TrimSpace(string(out)), err
}

// BuildContext assembles the full context string for the system prompt.
func BuildContext() string {
	return BuildContextWithDirs(nil)
}

// BuildStartupContextWithDirs assembles only the cheap context needed before
// the first UI paint. Expensive repository scans are deferred.
func BuildStartupContextWithDirs(addDirs []string) string {
	cwd, _ := os.Getwd()
	return BuildWorkspaceStartupContext(cwd, addDirs)
}

// BuildWorkspaceStartupContext describes an explicit session workspace.
func BuildWorkspaceStartupContext(cwd string, addDirs []string) string {
	cwd, extras := WorkspaceContextDirs(cwd, addDirs)
	parts := []string{"Working directory: " + cwd}
	for _, dir := range extras {
		parts = append(parts, "Additional directory: "+dir)
	}
	return strings.Join(parts, "\n")
}

// BuildDeferredContextWithDirs assembles the heavier repository-specific
// context that can safely be appended after the initial UI render.
func BuildDeferredContextWithDirs(addDirs []string) string {
	cwd, _ := os.Getwd()
	var parts []string
	for _, part := range []string{GitContext(), BuildInstructionContext(cwd, addDirs)} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "\n")
}

// BuildInstructionContext returns the instructions of the user and the project,
// such as AGENTS.md, for a session in the folder cwd.
func BuildInstructionContext(cwd string, addDirs []string) string {
	cwd, extras := WorkspaceContextDirs(cwd, addDirs)
	var parts []string
	// P0-2 multi-level loader, with the P1-3 hierarchy hook: a
	// paths:-scoped instruction file is kept out of the startup prompt
	// and delivered on demand (HierarchyForPath) when a matching file
	// is accessed. Unscoped files load exactly as P0-2 merged them.
	// P1-3 hook: unscoped .reflect/rules/*.md load at startup; scoped rules
	// load on demand via the Read-tool hierarchy hook. Both come from
	// LoadInstructionInventory — the same classification the /context
	// inspector renders — so prompt and inspector cannot drift.
	inventory := LoadInstructionInventory(cwd)
	if formatted := FormatInstructions(inventory.Startup); formatted != "" {
		parts = append(parts, formatted)
	}
	if inventory.GlobalRules.Text != "" {
		parts = append(parts, inventory.GlobalRules.Text)
	}
	// Cross-agent files come from the inventory's records — the same
	// loader records the /context inspector renders — so prompt and
	// inspector cannot drift. Records dropped by the unified 32 KiB
	// budget are not injected; they are named in the combined dropped
	// warning below (dropped AGENTS files warn inside FormatInstructions).
	for _, rec := range inventory.CrossAgent {
		if rec.Dropped {
			continue
		}
		parts = append(parts, rec.Text())
	}
	if dropped := droppedByUnifiedBudget(inventory); len(dropped) > 0 {
		parts = append(parts, "[WARNING: instruction files dropped due to the 32KiB total instruction cap: "+strings.Join(dropped, ", ")+"]")
	}
	for _, dir := range extras {
		// Additional directories contribute only their project files; the
		// personal user file is already included once above.
		files := excludePathScopedInstructions(loadInstructionFiles(dir, instructionLoadOptions{skipUser: true}))
		if formatted := FormatInstructions(files); formatted != "" {
			parts = append(parts, "Additional directory instructions ("+dir+"):\n"+formatted)
		}
	}
	return strings.Join(parts, "\n")
}

// droppedByUnifiedBudget lists the paths of cross-agent and unscoped
// rule files dropped by the unified 32 KiB budget, in shed order
// (cross-agent tier before rule tier). Dropped AGENTS-family startup
// files are not included: FormatInstructions already warns about them.
func droppedByUnifiedBudget(inv InstructionInventory) []string {
	var dropped []string
	for _, rec := range inv.CrossAgent {
		if rec.Dropped {
			dropped = append(dropped, rec.Path)
		}
	}
	for _, f := range inv.GlobalRules.Files {
		if f.Dropped {
			dropped = append(dropped, f.Path)
		}
	}
	return dropped
}

// BuildContextWithDirs assembles context including additional user-specified directories.
func BuildContextWithDirs(addDirs []string) string {
	startupCtx := BuildStartupContextWithDirs(addDirs)
	deferredCtx := BuildDeferredContextWithDirs(addDirs)
	switch {
	case startupCtx == "":
		return deferredCtx
	case deferredCtx == "":
		return startupCtx
	default:
		return startupCtx + "\n" + deferredCtx
	}
}

// WorkspaceContextDirs normalizes the session root and operator-supplied
// additional directories. Relative flags are resolved from the host's launch
// directory, independently of workspaces selected by protocol clients.
func WorkspaceContextDirs(cwd string, addDirs []string) (string, []string) {
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	var extras []string
	for _, dir := range addDirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
		if dir == cwd {
			continue
		}
		extras = append(extras, dir)
	}
	return cwd, extras
}

// CrossAgentInstruction is one cross-agent instruction file (CLAUDE.md
// and friends) as actually injected into the startup prompt: the record
// the prompt path consumes and the /context inspector renders, so the
// two share a single source of truth.
type CrossAgentInstruction struct {
	Path     string // full path of the file on disk
	Name     string // file name as listed in the loader table (e.g. CLAUDE.md)
	Format   string // cross-agent format toggle name (e.g. claude)
	Bytes    int    // original on-disk size in bytes
	Injected int    // bytes actually injected: Bytes capped at maxAgentsMDSize, then the unified 32 KiB total
	// Truncated reports that Content was shortened by the per-file cap
	// or by the unified 32 KiB total budget.
	Truncated bool
	// Dropped reports that the file was dropped entirely by the unified
	// 32 KiB total budget (Injected is then 0).
	Dropped bool
	Content string // injected text (post-truncation, without the header line)
}

// Text renders the record exactly as the prompt path has always emitted
// it, so consuming records changes no prompt bytes. A record dropped
// by the unified budget renders nothing: it is not injected.
func (c CrossAgentInstruction) Text() string {
	if c.Dropped {
		return ""
	}
	return fmt.Sprintf("Cross-agent instructions (%s):\n%s", c.Name, c.Content)
}

// crossAgentFileTable is the per-format gate table for cross-agent
// instruction files: file name (relative to cwd) and the
// Settings.InstructionFormats toggle that gates it.
// MERGE NOTE (P0-2): this table is the per-format gate site; fold it
// into the rewritten loader's format registry when rebasing.
var crossAgentFileTable = []struct {
	name   string
	format string
}{
	{"CLAUDE.md", "claude"},
	{"CLAUDE.local.md", "claude"},
	{"GEMINI.md", "gemini"},
	{".cursorrules", "cursor"},
	{".github/copilot-instructions.md", "copilot"},
	{"crush.md", "crush"},
	{"CRUSH.md", "crush"},
}

// loadCrossAgentInstructionRecords is the loader call both the prompt
// path (via LoadInstructionInventory) and the /context inspector share.
func loadCrossAgentInstructionRecords(cwd string) []CrossAgentInstruction {
	return loadCrossAgentInstructionsWithSettingsRecords(cwd, LoadSettings())
}

// loadCrossAgentInstructionsWithSettings is the settings-aware variant:
// formats disabled via Settings.InstructionFormats are skipped entirely.
func loadCrossAgentInstructionsWithSettings(cwd string, s Settings) []string {
	records := loadCrossAgentInstructionsWithSettingsRecords(cwd, s)
	parts := make([]string, 0, len(records))
	for _, rec := range records {
		parts = append(parts, rec.Text())
	}
	return parts
}

// loadCrossAgentInstructionsWithSettingsRecords loads the cross-agent
// files present under cwd whose format is enabled in s, applying the
// maxAgentsMDSize cap and recording the original/injected byte counts.
func loadCrossAgentInstructionsWithSettingsRecords(cwd string, s Settings) []CrossAgentInstruction {
	var records []CrossAgentInstruction
	for _, file := range crossAgentFileTable {
		if !FormatEnabled(s, file.format) {
			continue
		}
		path := filepath.Join(cwd, file.name)
		data, err := os.ReadFile(path) // #nosec G304 -- cwd is the process working directory; name is drawn from a fixed constant list
		if err != nil {
			continue
		}
		content := string(data)
		rec := CrossAgentInstruction{
			Path:    path,
			Name:    file.name,
			Format:  file.format,
			Bytes:   len(data),
			Content: content,
		}
		if len(content) > maxAgentsMDSize {
			rec.Content = truncateToUTF8Boundary(content, maxAgentsMDSize)
			rec.Truncated = true
		}
		rec.Injected = len(rec.Content)
		records = append(records, rec)
	}
	return records
}
