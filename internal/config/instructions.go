package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Instruction-file caps from the AGENTS.md spec (repo-root AGENTS.md §1):
// each AGENTS-family file is capped at 8 KiB, and the total included
// content across all startup-loaded instruction sources is capped at
// 32 KiB. The standalone loader below applies that total to the
// AGENTS/ZERO chain alone (legacy API); the startup prompt path applies
// the same total across every startup source via
// applyUnifiedInstructionBudget (see LoadInstructionInventory).
const (
	maxInstructionFileSize  = 8 * 1024
	maxInstructionTotalSize = 32 * 1024
)

// Startup instruction precedence tiers for the unified 32 KiB budget,
// lowest precedence first. On overflow bytes are shed tier by tier, and
// within a tier in emission order: the user file first, then cross-agent
// files in crossAgentFileTable order, then unscoped .reflect/rules in
// filename order, then the project AGENTS chain from git root to cwd
// (root sheds before leaf). See docs/plans/top20-improve3-batch-b.md.
const (
	instructionTierUser = iota
	instructionTierCrossAgent
	instructionTierRule
	instructionTierProject
)

// LoadedInstruction describes one instruction file considered by the loader,
// including files dropped by the total cap so inspectors can show exactly
// what did and did not load.
type LoadedInstruction struct {
	// Path is the absolute on-disk path (actual casing preserved).
	Path string
	// Bytes is the original on-disk size of the file.
	Bytes int
	// Content is the text included in the merged instructions for this
	// file, after the per-file cap, `@path` expansion, and any total-cap
	// truncation. It is empty for a file dropped by the total cap.
	Content string
	// Truncated reports that Content was shortened by a cap, or that the
	// file was dropped entirely by the total cap.
	Truncated bool
	// Dropped reports that the file was dropped entirely by the total cap
	// (lowest-precedence overflow is dropped first).
	Dropped bool
	// User reports that this is the personal ~/.reflect/ZERO.md file,
	// which has the lowest precedence.
	User bool
	// Kind classifies hierarchy-loaded files ("rule" for
	// .reflect/rules/*.md, "agents" for AGENTS.md-family files). The
	// primary loader leaves it empty; hierarchy.go sets it. This field
	// unifies the P0-2 loader type with the P1-3 hierarchy type (both
	// were named LoadedInstruction on their branches).
	Kind string
	// Paths holds the `paths:` globs when the file is paths-scoped
	// (a .reflect/rules file or a scoped instruction file deferred to
	// on-demand delivery). It is empty for unscoped files. Set by the
	// hierarchy loader and the instruction inventory (inspector.go);
	// the primary loader leaves it empty.
	Paths []string
}

type instructionLoadOptions struct {
	// skipUser omits the personal user file (used for additional project
	// directories so the user file is not duplicated per extra dir).
	skipUser bool
	// userPath, when non-empty, is an explicit user instruction file
	// (used by tests); an empty value resolves the user file normally.
	userPath string
	// skipTotalCap omits the standalone AGENTS-only total cap. The
	// inventory path sets it because applyUnifiedInstructionBudget
	// applies the one combined 32 KiB budget across all startup
	// sources instead (paths-scoped files must not consume it).
	skipTotalCap bool
}

// LoadInstructionFiles returns the instruction files loaded from the current
// directory: the personal user file first (lowest precedence), then project
// files from the git root down to the current directory (general to
// specific).
func LoadInstructionFiles() []LoadedInstruction {
	dir, _ := os.Getwd()
	return LoadInstructionFilesFrom(dir)
}

// LoadInstructionFilesFrom returns the instruction files loaded starting at
// start. See LoadInstructionFiles for ordering.
func LoadInstructionFilesFrom(start string) []LoadedInstruction {
	return loadInstructionFiles(start, instructionLoadOptions{})
}

func loadInstructionFiles(start string, opts instructionLoadOptions) []LoadedInstruction {
	dir := start
	if dir == "" {
		dir, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}

	files := make([]LoadedInstruction, 0, 8)

	// Lowest precedence: the personal user file, injected before all
	// project files so project guidelines win on conflict.
	userAbs := ""
	if userPath := resolveUserFile(opts); userPath != "" {
		if abs, err := filepath.Abs(userPath); err == nil {
			userAbs = abs
		}
		if f, ok := readInstructionFile(userPath, true); ok {
			files = append(files, f)
		}
	}

	// Project files, general (nearest git root) to specific (start).
	for _, level := range instructionDirs(dir) {
		path, ok := findInstructionFileAt(level)
		if !ok {
			continue
		}
		// Never load the same physical file twice (the user file can
		// also sit on the project walk when start is inside it).
		if userAbs != "" && path == userAbs {
			continue
		}
		if f, ok := readInstructionFile(path, false); ok {
			files = append(files, f)
		}
	}

	if !opts.skipTotalCap {
		applyInstructionTotalCap(files)
	}
	return files
}

// instructionDirs returns the directories from the nearest git root (or the
// filesystem root when no repo is found, preserving the legacy walk) down to
// start, inclusive at both ends.
func instructionDirs(start string) []string {
	root := gitRoot(start)
	var up []string
	dir := start
	for {
		up = append(up, dir)
		if root != "" && dir == root {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	for i, j := 0, len(up)-1; i < j; i, j = i+1, j-1 {
		up[i], up[j] = up[j], up[i]
	}
	return up
}

// findInstructionFileAt returns the first matching instruction file at one
// directory level, in spec priority order: AGENTS.md, then ZERO.md, then
// .zero/AGENTS.md. The legacy .agents/AGENTS.md layout is kept as a final
// fallback so repositories using it keep working. Basenames (and the
// .zero/.agents directory names) match case-insensitively.
func findInstructionFileAt(dir string) (string, bool) {
	if path, ok := findCaseInsensitiveFile(dir, "AGENTS.md"); ok {
		return path, true
	}
	if path, ok := findCaseInsensitiveFile(dir, "ZERO.md"); ok {
		return path, true
	}
	if sub, ok := findCaseInsensitiveDir(dir, ".zero"); ok {
		if path, ok := findCaseInsensitiveFile(sub, "AGENTS.md"); ok {
			return path, true
		}
	}
	if sub, ok := findCaseInsensitiveDir(dir, ".agents"); ok {
		if path, ok := findCaseInsensitiveFile(sub, "AGENTS.md"); ok {
			return path, true
		}
	}
	return "", false
}

// findCaseInsensitiveFile returns the path of a regular file in dir whose
// name equals base under case folding. An exact-case match wins; remaining
// ties break on the lexicographically smallest name for determinism.
func findCaseInsensitiveFile(dir, base string) (string, bool) {
	if info, err := os.Stat(filepath.Join(dir, base)); err == nil && !info.IsDir() {
		return filepath.Join(dir, base), true
	}
	matches := caseInsensitiveEntries(dir, base, false)
	if len(matches) == 0 {
		return "", false
	}
	sort.Strings(matches)
	return filepath.Join(dir, matches[0]), true
}

func findCaseInsensitiveDir(dir, base string) (string, bool) {
	if info, err := os.Stat(filepath.Join(dir, base)); err == nil && info.IsDir() {
		return filepath.Join(dir, base), true
	}
	matches := caseInsensitiveEntries(dir, base, true)
	if len(matches) == 0 {
		return "", false
	}
	sort.Strings(matches)
	return filepath.Join(dir, matches[0]), true
}

func caseInsensitiveEntries(dir, base string, wantDir bool) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var matches []string
	for _, e := range entries {
		if e.IsDir() != wantDir {
			continue
		}
		if strings.EqualFold(e.Name(), base) {
			matches = append(matches, e.Name())
		}
	}
	return matches
}

// resolveUserFile returns the personal user instruction file path, or "".
// With an explicit userPath it resolves that file (case-insensitively in
// its directory); with skipUser it returns ""; otherwise it searches, in
// order, $REFLECT_CONFIG_DIR, ~/.reflect, and the OS user config dir's
// reflect folder (%AppData%\reflect on Windows), returning the first
// ZERO.md (case-insensitive) that exists.
func resolveUserFile(opts instructionLoadOptions) string {
	if opts.skipUser {
		return ""
	}
	if opts.userPath != "" {
		path := opts.userPath
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if found, ok := findCaseInsensitiveFile(filepath.Dir(path), filepath.Base(path)); ok {
			return found
		}
		return ""
	}
	seen := make(map[string]bool)
	var dirs []string
	add := func(d string) {
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		dirs = append(dirs, d)
	}
	add(strings.TrimSpace(os.Getenv("REFLECT_CONFIG_DIR")))
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".reflect"))
	}
	if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
		add(filepath.Join(cfg, "reflect"))
	}
	for _, dir := range dirs {
		if path, ok := findCaseInsensitiveFile(dir, "ZERO.md"); ok {
			return path
		}
	}
	return ""
}

func readInstructionFile(path string, user bool) (LoadedInstruction, bool) {
	data, err := os.ReadFile(path) // #nosec G304 -- path is a fixed instruction filename under a walked ancestor, the user config dir, or a test-supplied fixture
	if err != nil {
		return LoadedInstruction{}, false
	}
	raw := string(data)
	truncated := false
	if len(data) > maxInstructionFileSize {
		raw = truncateToUTF8Boundary(raw, maxInstructionFileSize)
		truncated = true
	}
	// Expand `@path` references relative to the file's own directory,
	// bounded by that directory's git root, as before.
	content := expandContextReferences(raw, filepath.Dir(path), gitRoot(filepath.Dir(path)))
	return LoadedInstruction{
		Path:      path,
		Bytes:     len(data),
		Content:   content,
		Truncated: truncated,
		User:      user,
	}, true
}

// applyInstructionTotalCap enforces the 32 KiB total cap over the
// AGENTS/ZERO chain alone (standalone loader; see
// applyUnifiedInstructionBudget for the startup prompt path). Overflow
// is shed from the lowest-precedence files first (the slice is ordered
// lowest precedence first): a file is dropped entirely when the
// remaining excess covers it, otherwise truncated to fit.
func applyInstructionTotalCap(files []LoadedInstruction) {
	total := 0
	for _, f := range files {
		total += len(f.Content)
	}
	excess := total - maxInstructionTotalSize
	if excess <= 0 {
		return
	}
	for i := range files {
		if excess <= 0 {
			break
		}
		n := len(files[i].Content)
		if n == 0 {
			continue
		}
		if n <= excess {
			files[i].Content = ""
			files[i].Dropped = true
			files[i].Truncated = true
			excess -= n
			continue
		}
		// Snap to a rune boundary; inspectors report len(Content),
		// so the post-snap length is the exact included-byte count.
		// The total may land up to 3 bytes under the cap (within budget).
		files[i].Content = truncateToUTF8Boundary(files[i].Content, n-excess)
		files[i].Truncated = true
		excess = 0
	}
}

// unifiedBudgetEntry is one startup-loaded file in shed order: tier
// (instructionTier* constants) then seq (emission order within the tier).
type unifiedBudgetEntry struct {
	tier int
	seq  int
	// contentLen/drop/truncate operate on the owning slice element.
	contentLen func() int
	drop       func()
	truncate   func(keep int)
}

// applyUnifiedInstructionBudget enforces the single 32 KiB total over all
// startup-loaded instruction content: the startup AGENTS/ZERO files
// (user file + unscoped project chain), the cross-agent records, and the
// unscoped .reflect/rules files. Per-file caps have already been applied
// by each source's loader and are not revisited. Bytes counted are
// included content lengths (post per-file cap and expansion), matching
// applyInstructionTotalCap. Overflow sheds lowest precedence first (see
// the instructionTier* constants): a file is dropped entirely when the
// remaining excess covers it, otherwise the boundary file is truncated.
// Under budget this is a no-op, so prompt output is unchanged.
func applyUnifiedInstructionBudget(startup []LoadedInstruction, cross []CrossAgentInstruction, rules []LoadedInstruction) {
	entries := make([]unifiedBudgetEntry, 0, len(startup)+len(cross)+len(rules))
	for i := range startup {
		f := &startup[i]
		tier := instructionTierProject
		if f.User {
			tier = instructionTierUser
		}
		entries = append(entries, unifiedBudgetEntry{
			tier: tier,
			seq:  i,
			contentLen: func() int {
				return len(f.Content)
			},
			drop: func() {
				f.Content = ""
				f.Dropped = true
				f.Truncated = true
			},
			truncate: func(keep int) {
				f.Content = truncateToUTF8Boundary(f.Content, keep)
				f.Truncated = true
			},
		})
	}
	for i := range cross {
		rec := &cross[i]
		entries = append(entries, unifiedBudgetEntry{
			tier: instructionTierCrossAgent,
			seq:  i,
			contentLen: func() int {
				return len(rec.Content)
			},
			drop: func() {
				rec.Content = ""
				rec.Dropped = true
				rec.Truncated = true
				rec.Injected = 0
			},
			truncate: func(keep int) {
				rec.Content = truncateToUTF8Boundary(rec.Content, keep)
				rec.Truncated = true
				// Injected must be the post-snap length actually emitted.
				rec.Injected = len(rec.Content)
			},
		})
	}
	for i := range rules {
		f := &rules[i]
		entries = append(entries, unifiedBudgetEntry{
			tier: instructionTierRule,
			seq:  i,
			contentLen: func() int {
				return len(f.Content)
			},
			drop: func() {
				f.Content = ""
				f.Dropped = true
				f.Truncated = true
			},
			truncate: func(keep int) {
				f.Content = truncateToUTF8Boundary(f.Content, keep)
				f.Truncated = true
			},
		})
	}
	sort.SliceStable(entries, func(a, b int) bool {
		if entries[a].tier != entries[b].tier {
			return entries[a].tier < entries[b].tier
		}
		return entries[a].seq < entries[b].seq
	})

	total := 0
	for _, e := range entries {
		total += e.contentLen()
	}
	excess := total - maxInstructionTotalSize
	if excess <= 0 {
		return
	}
	for _, e := range entries {
		if excess <= 0 {
			break
		}
		n := e.contentLen()
		if n == 0 {
			continue
		}
		if n <= excess {
			e.drop()
			excess -= n
			continue
		}
		e.truncate(n - excess)
		excess = 0
	}
}

// FormatInstructions renders loaded instruction files as labeled sections
// for the system prompt: the user file as `## User guidelines`, project
// files as `## Project guidelines (<path>)`, in precedence order.
func FormatInstructions(files []LoadedInstruction) string {
	var sections []string
	var dropped []string
	for _, f := range files {
		if f.Dropped {
			dropped = append(dropped, f.Path)
			continue
		}
		if f.Content == "" {
			continue
		}
		var b strings.Builder
		if f.User {
			fmt.Fprintf(&b, "## User guidelines (%s)\n\nPersonal preference across projects; project guidelines below take precedence on conflict.\n\n%s", f.Path, f.Content)
		} else {
			fmt.Fprintf(&b, "## Project guidelines (%s)\n\n%s", f.Path, f.Content)
		}
		if f.Truncated {
			b.WriteString("\n\n[WARNING: instruction file truncated to fit the 8KiB-per-file / 32KiB-total instruction caps: " + f.Path + "]")
		}
		sections = append(sections, b.String())
	}
	if len(dropped) > 0 {
		sections = append(sections, "[WARNING: instruction files dropped due to the 32KiB total instruction cap: "+strings.Join(dropped, ", ")+"]")
	}
	return strings.Join(sections, "\n\n")
}

// FormatInstructionInspector renders a short list of loaded instruction
// files (path, original bytes, and truncated/dropped/user flags) for
// /context-style inspection.
func FormatInstructionInspector(files []LoadedInstruction) string {
	if len(files) == 0 {
		return "No instruction files loaded."
	}
	lines := []string{fmt.Sprintf("Loaded instruction files (%d):", len(files))}
	for _, f := range files {
		lines = append(lines, instructionInspectorLine(f.Path, f.Bytes, loadedInstructionFlags(f)))
	}
	return strings.Join(lines, "\n")
}

// loadedInstructionFlags renders the user/truncated/dropped flags for
// one loaded instruction file, in inspector order. Truncated and
// dropped files also carry their final included byte count (len of
// Content after every cap, 0 when dropped).
func loadedInstructionFlags(f LoadedInstruction) []string {
	var flags []string
	if f.User {
		flags = append(flags, "user")
	}
	switch {
	case f.Dropped:
		flags = append(flags, fmt.Sprintf("dropped: 32KiB total cap (included %d bytes)", len(f.Content)))
	case f.Truncated:
		flags = append(flags, fmt.Sprintf("truncated (included %d bytes)", len(f.Content)))
	}
	return flags
}

// instructionInspectorLine renders one `- path (n bytes) [flags]` line.
func instructionInspectorLine(path string, bytes int, flags []string) string {
	line := fmt.Sprintf("- %s (%d bytes)", path, bytes)
	if len(flags) > 0 {
		line += " [" + strings.Join(flags, ", ") + "]"
	}
	return line
}

// mergedLegacyContent renders files for the legacy LoadAgentsMD[From] API:
// a single loaded file keeps its historical bare-content return value,
// while multiple files use the labeled FormatInstructions sections.
func mergedLegacyContent(files []LoadedInstruction) string {
	var included []LoadedInstruction
	for _, f := range files {
		if !f.Dropped && f.Content != "" {
			included = append(included, f)
		}
	}
	if len(included) == 0 {
		return ""
	}
	if len(files) == 1 {
		f := included[0]
		if f.Truncated {
			return f.Content + "\n\n[WARNING: instruction file truncated to fit the 8KiB-per-file / 32KiB-total instruction caps: " + f.Path + "]"
		}
		return f.Content
	}
	return FormatInstructions(files)
}
