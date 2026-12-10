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

// LoadAgentDir returns the path to .agent/ if it exists.
func LoadAgentDir() string {
	dir, _ := os.Getwd()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	p := filepath.Join(dir, ".agent")
	if info, err := os.Stat(p); err == nil && info.IsDir() {
		return p
	}
	return ""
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
	cwd, extras := WorkspaceContextDirs(cwd, addDirs)
	var parts []string
	if git := GitContext(); git != "" {
		parts = append(parts, git)
	}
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
	parts = append(parts, loadCrossAgentInstructions(cwd)...)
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

func loadCrossAgentInstructions(cwd string) []string {
	return loadCrossAgentInstructionsWithSettings(cwd, LoadSettings())
}

// loadCrossAgentInstructionsWithSettings is the settings-aware variant:
// formats disabled via Settings.InstructionFormats are skipped entirely.
// MERGE NOTE (P0-2): the file table below is the per-format gate site;
// fold it into the rewritten loader's format registry when rebasing.
func loadCrossAgentInstructionsWithSettings(cwd string, s Settings) []string {
	crossAgentFiles := []struct {
		name   string
		format string
	}{
		{"CLAUDE.md", "claude"}, {"CLAUDE.local.md", "claude"},
		{"GEMINI.md", "gemini"},
		{".cursorrules", "cursor"},
		{".github/copilot-instructions.md", "copilot"},
		{"crush.md", "crush"}, {"CRUSH.md", "crush"},
	}
	var parts []string
	for _, file := range crossAgentFiles {
		if !FormatEnabled(s, file.format) {
			continue
		}
		name := file.name
		data, err := os.ReadFile(filepath.Join(cwd, name)) // #nosec G304 -- cwd is the process working directory; name is drawn from a fixed constant list
		if err != nil {
			continue
		}
		content := string(data)
		if len(content) > maxAgentsMDSize {
			content = content[:maxAgentsMDSize]
		}
		parts = append(parts, fmt.Sprintf("Cross-agent instructions (%s):\n%s", name, content))
	}
	return parts
}
