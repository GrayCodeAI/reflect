package config

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Instruction hierarchy (P1-3 / G18 step 2): paths-scoped rules,
// subdirectory AGENTS.md on-demand loading, @import expansion with an
// external-import approval seam, per-format toggles, and an additive token
// budget for hierarchy content.
//
// This file is intentionally additive: it does not rewrite the primary
// loader in config.go (LoadAgentsMDFrom). P0-2 (fix/instruction-loader-truth)
// is rewriting that loader in parallel; see the MERGE NOTES in
// docs/plans/top20-p1-instruction-hierarchy.md. The budget constants below
// mirror the P0-2 spec caps (8 KiB/file, 32 KiB total) so the integrator can
// reconcile them with the rewritten loader's caps in one place.

// Budgets for hierarchy additions (scoped rules + subtree files + imports).
// Bytes are used as a conservative token proxy (roughly 4 bytes/token worst
// case); the primary AGENTS.md load keeps its existing 10 KB cap.
const (
	// MaxHierarchyFileBytes caps a single hierarchy file body.
	MaxHierarchyFileBytes = 8 << 10 // 8 KiB
	// DefaultHierarchyBudgetBytes caps the total hierarchy text produced by
	// one load (startup global rules, or one on-demand access).
	DefaultHierarchyBudgetBytes = 32 << 10 // 32 KiB
	// DefaultHierarchySessionBudgetBytes caps the total on-demand hierarchy
	// block bytes delivered to the model over one whole session, across
	// every tool call (the per-call DefaultHierarchyBudgetBytes cap still
	// applies within each call). 256 KiB = 8 per-call budgets: enough for a
	// long session touching many subtrees, small enough that hierarchy text
	// stays a bounded fraction of a long transcript. This is a tuneable
	// default needing product sign-off (see
	// docs/plans/top20-improve4-batch-d.md); it only ever reduces injected
	// bytes versus the previous unbounded-per-session delivery. Override
	// with REFLECT_HIERARCHY_SESSION_BUDGET_BYTES (see
	// HierarchySessionBudgetBytesFromEnv).
	DefaultHierarchySessionBudgetBytes = 256 << 10 // 256 KiB
	// HierarchyPartialClaimThresholdBytes is the minimum partial delivery
	// that counts as "delivered" for per-session dedup: a file whose block
	// was cut off by a budget after at least this many bytes reached the
	// model is marked delivered and never re-sent (re-sending would repeat
	// the same prefix, since the formatter has no resume offset), while a
	// shorter stub fragment does not burn the claim and may be delivered in
	// full by a later call. Tied to MaxHierarchyFileBytes: a stub is less
	// than one max-size file's worth of instructions.
	HierarchyPartialClaimThresholdBytes = MaxHierarchyFileBytes // 8 KiB
	// MaxImportDepth caps @import/@ref recursion for hierarchy files.
	MaxImportDepth = 3
	// maxImportFileBytes caps a single imported file (mirrors context_refs.go).
	maxImportFileBytes = 128 << 10 // 128 KiB
)

// HierarchySessionBudgetBytesFromEnv resolves the per-session on-demand
// hierarchy budget from REFLECT_HIERARCHY_SESSION_BUDGET_BYTES, following
// the repo's numeric env convention (TrimSpace + Atoi + >0, as in
// daemon REFLECT_DAEMON_MAX_CONCURRENT): unset, empty, zero, negative, or
// unparseable values fall back to DefaultHierarchySessionBudgetBytes.
func HierarchySessionBudgetBytesFromEnv() int {
	if v := strings.TrimSpace(os.Getenv("REFLECT_HIERARCHY_SESSION_BUDGET_BYTES")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return DefaultHierarchySessionBudgetBytes
}

// InstructionFormatNames lists the cross-agent formats that
// Settings.InstructionFormats can enable or disable. Absent keys mean
// enabled (backward compatible).
var InstructionFormatNames = []string{"claude", "gemini", "cursor", "copilot", "crush"}

// FormatEnabled reports whether loading of the named cross-agent format is
// enabled in s. Unknown formats and absent keys default to enabled.
func FormatEnabled(s Settings, format string) bool {
	format = strings.ToLower(strings.TrimSpace(format))
	if s.InstructionFormats == nil {
		return true
	}
	enabled, ok := s.InstructionFormats[format]
	if !ok {
		return true
	}
	return enabled
}

// ValidInstructionFormat reports whether name is a known toggle key.
func ValidInstructionFormat(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, f := range InstructionFormatNames {
		if f == name {
			return true
		}
	}
	return false
}

// HierarchyOptions tunes one hierarchy load.
type HierarchyOptions struct {
	// BudgetBytes caps total emitted hierarchy text; 0 means
	// DefaultHierarchyBudgetBytes.
	BudgetBytes int
	// ApproveExternalImport is consulted for imports resolving outside the
	// git root and the user's own reflect config dirs. Nil means deny
	// (fail-closed): the import is skipped with a warning marker.
	ApproveExternalImport func(absPath string) bool
}

func (o HierarchyOptions) budget() int {
	if o.BudgetBytes > 0 {
		return o.BudgetBytes
	}
	return DefaultHierarchyBudgetBytes
}

// LoadedInstruction is defined in instructions.go (P0-2 loader, unified
// with the hierarchy fields Path/Kind/Content via its Kind field).

// HierarchyResult is the outcome of one hierarchy load.
type HierarchyResult struct {
	// Text is the formatted, budget-truncated block ready for context.
	Text string
	// Files lists every selected file (pre-budget-truncation contents).
	Files []LoadedInstruction
	// Warnings collects non-fatal problems (missing/cyclic/denied imports,
	// truncations). Warnings never fail the load.
	Warnings []string
}

// hierarchyBlock renders one file's hierarchy block, exactly as
// FormatLoadedInstructions has always emitted it.
func hierarchyBlock(f LoadedInstruction) string {
	return fmt.Sprintf("Hierarchy instructions (%s):\n%s", f.Path, f.Content)
}

// HierarchyBlockBytes returns the length of the formatted block for one
// file (the "Hierarchy instructions (<path>):" header plus its content).
// It is the per-file delivered-bytes unit FormatLoadedInstructionsWithReport
// reports and the candidate size on-demand delivery claims against the
// per-session budget (see docs/plans/top20-improve4-batch-d.md).
func HierarchyBlockBytes(f LoadedInstruction) int {
	return len(hierarchyBlock(f))
}

// DeliveredInstruction reports how much of one file's hierarchy block a
// FormatLoadedInstructionsWithReport call actually emitted.
type DeliveredInstruction struct {
	// Path is the file the block was rendered for.
	Path string
	// BlockBytes is the full formatted block length (HierarchyBlockBytes).
	BlockBytes int
	// DeliveredBytes is the number of block bytes written before the
	// budget cut the output off: BlockBytes when fully delivered, a
	// partial prefix when truncated mid-block, and 0 when the budget was
	// already exhausted before this file started (truncated away).
	DeliveredBytes int
	// FullyDelivered reports DeliveredBytes == BlockBytes, judged before
	// the formatter's trailing-newline trim (a fully delivered final block
	// whose content ends in newlines loses those newlines to the trim but
	// still counts as fully delivered).
	FullyDelivered bool
}

// FormattedInstructions is the result of FormatLoadedInstructionsWithReport:
// the rendered text plus the exact per-file delivery accounting.
type FormattedInstructions struct {
	// Text is byte-identical to FormatLoadedInstructions for the same
	// files and budget.
	Text string
	// Delivered holds one entry per input file, in input order. The sum
	// of DeliveredBytes is the delivered block-byte total charged against
	// a session hierarchy budget; inter-block separators and the
	// truncation marker are not attributed to any file.
	Delivered []DeliveredInstruction
}

// FormatLoadedInstructions renders loaded files under a byte budget. The
// budget is applied in order; once exhausted the remainder is replaced by a
// truncation marker.
func FormatLoadedInstructions(files []LoadedInstruction, budget int) string {
	return FormatLoadedInstructionsWithReport(files, budget).Text
}

// FormatLoadedInstructionsWithReport is FormatLoadedInstructions plus
// per-file delivered-byte accounting (see DeliveredInstruction). The
// session-budget claim in on-demand delivery settles against these numbers
// so a file truncated away by the per-call budget (DeliveredBytes == 0)
// does not burn its claim.
func FormatLoadedInstructionsWithReport(files []LoadedInstruction, budget int) FormattedInstructions {
	if budget <= 0 {
		budget = DefaultHierarchyBudgetBytes
	}
	delivered := make([]DeliveredInstruction, len(files))
	for i, f := range files {
		delivered[i] = DeliveredInstruction{Path: f.Path, BlockBytes: len(hierarchyBlock(f))}
	}
	var b strings.Builder
	for i, f := range files {
		block := hierarchyBlock(f)
		if b.Len()+len(block) > budget {
			remaining := budget - b.Len()
			if remaining > 0 {
				// Snap the mid-block cut to a rune boundary and report
				// the post-snap length so delivered-byte accounting
				// stays exact against the bytes actually written.
				snapped := truncateToUTF8Boundary(block, remaining)
				b.WriteString(snapped)
				delivered[i].DeliveredBytes = len(snapped)
			}
			b.WriteString("\n[... hierarchy instructions truncated to budget ...]\n")
			break
		}
		b.WriteString(block)
		b.WriteString("\n")
		delivered[i].DeliveredBytes = len(block)
		delivered[i].FullyDelivered = true
	}
	return FormattedInstructions{
		Text:      strings.TrimRight(b.String(), "\n"),
		Delivered: delivered,
	}
}

// formatHierarchyFiles renders files with no additional formatting
// budget, skipping files dropped by the unified 32 KiB budget. Used
// after applyUnifiedInstructionBudget has already decided inclusion, so
// blocks are identical to FormatLoadedInstructions whenever that
// function's budget does not bite.
func formatHierarchyFiles(files []LoadedInstruction) string {
	var b strings.Builder
	for _, f := range files {
		if f.Dropped {
			continue
		}
		b.WriteString(hierarchyBlock(f))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// GlobalRules loads unscoped rules from <root>/.reflect/rules/*.md for
// session startup. Scoped rules (paths: frontmatter) are excluded here;
// they load on demand via HierarchyForPath.
func GlobalRules(cwd string, opts HierarchyOptions) HierarchyResult {
	root := hierarchyRoot(cwd, cwd)
	rules := loadRuleFiles(root)
	var files []LoadedInstruction
	var warnings []string
	for _, r := range rules {
		if r.scoped {
			continue
		}
		f, w := prepareHierarchyFile(r, root, opts)
		warnings = append(warnings, w...)
		files = append(files, f)
	}
	return finishHierarchy(files, opts, warnings)
}

// HierarchyForPath returns the hierarchy instructions applicable when the
// agent accesses accessed (absolute or relative to cwd): paths-scoped rules
// whose globs match, plus AGENTS.md files from the accessed file's directory
// chain (root to leaf). The primary AGENTS.md that LoadAgentsMDFrom would
// load for cwd is excluded when unscoped (it is already in the system
// prompt); when it is paths-scoped it is included only on a glob match.
func HierarchyForPath(cwd, accessed string, opts HierarchyOptions) HierarchyResult {
	absAccessed := accessed
	if !filepath.IsAbs(absAccessed) {
		absAccessed = filepath.Join(cwd, accessed)
	}
	if abs, err := filepath.Abs(absAccessed); err == nil {
		absAccessed = abs
	}
	root := hierarchyRoot(cwd, absAccessed)
	relSlash := relToRootSlash(root, absAccessed)
	base := filepath.Base(absAccessed)

	primary := primaryAgentsMDPath(cwd)
	primaryScoped := false
	if primary != "" {
		if data, err := os.ReadFile(primary); err == nil { // #nosec G304 -- primary path is derived from the cwd ancestor walk with fixed filenames
			_, _, scoped := parsePathsFrontmatter(string(data))
			primaryScoped = scoped
		}
	}
	// P0-2 loads every unscoped instruction file on the cwd chain at
	// startup; those must not be re-delivered on Read. Scoped files are
	// filtered out of startup (excludePathScopedInstructions), so they
	// remain eligible here on a glob match.
	startup := startupInstructionPaths(cwd)

	var files []LoadedInstruction
	var warnings []string

	// 1. Scoped .reflect/rules/*.md matching the accessed path.
	for _, r := range loadRuleFiles(root) {
		if !r.scoped {
			continue
		}
		if !matchScopedPatterns(r.patterns, relSlash, base) {
			continue
		}
		f, w := prepareHierarchyFile(r, root, opts)
		warnings = append(warnings, w...)
		files = append(files, f)
	}

	// 2. Subtree AGENTS.md chain from root down to the accessed directory.
	// Per-directory selection uses the P0-2 loader's resolver
	// (findInstructionFileAt: AGENTS.md, ZERO.md, .zero/AGENTS.md,
	// .agents/AGENTS.md fallback).
	accessedDir := filepath.Dir(absAccessed)
	dirs := ancestorDirs(root, accessedDir)
	for _, dir := range dirs {
		p, ok := findInstructionFileAt(dir)
		if !ok {
			continue
		}
		data, err := os.ReadFile(p) // #nosec G304 -- dir is an ancestor of the accessed path bounded by the repo root; name is a fixed instruction filename
		if err != nil {
			continue
		}
		_, body, scoped := parsePathsFrontmatter(string(data))
		content := string(data)
		if scoped {
			content = body
		}
		isPrimary := primary != "" && sameAbsPath(p, primary)
		if (isPrimary && !primaryScoped) || startup[sameAbsKey(p)] {
			continue // already loaded at startup
		}
		if scoped && !matchScopedPatterns(pathsPatternsOf(string(data)), relSlash, base) {
			continue
		}
		rf := ruleFile{path: p, patterns: pathsPatternsOf(string(data)), scoped: scoped, content: content}
		f, w := prepareHierarchyFile(rf, root, opts)
		warnings = append(warnings, w...)
		files = append(files, f)
	}
	return finishHierarchy(files, opts, warnings)
}

func finishHierarchy(files []LoadedInstruction, opts HierarchyOptions, warnings []string) HierarchyResult {
	text := FormatLoadedInstructions(files, opts.budget())
	if len(text) > 0 && len(files) > 0 {
		// Surface budget truncation as a warning when the formatted text
		// hit the cap (marker present) so callers/tests can observe it
		// without string matching.
		if strings.Contains(text, "hierarchy instructions truncated to budget") {
			warnings = append(warnings, "hierarchy budget exhausted; remaining instructions truncated")
		}
	}
	return HierarchyResult{Text: text, Files: files, Warnings: warnings}
}

// --- rule discovery -------------------------------------------------------

type ruleFile struct {
	path     string
	patterns []string
	scoped   bool
	content  string // frontmatter-stripped body for rules; raw for AGENTS.md handled by caller
}

// loadRuleFiles reads <root>/.reflect/rules/*.md in filename order. Rule
// files always have their frontmatter stripped (this is the hierarchy
// format); AGENTS.md files keep frontmatter unless paths-scoped.
func loadRuleFiles(root string) []ruleFile {
	dir := filepath.Join(root, ".reflect", "rules")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(strings.ToLower(name), ".md") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var rules []ruleFile
	for _, name := range names {
		p := filepath.Join(dir, name)
		data, err := os.ReadFile(p) // #nosec G304 -- p is under <root>/.reflect/rules with a name from ReadDir
		if err != nil {
			continue
		}
		patterns, body, scoped := parsePathsFrontmatter(string(data))
		content := string(data)
		if hasFrontmatter(content) {
			content = body
		}
		rules = append(rules, ruleFile{path: p, patterns: patterns, scoped: scoped, content: content})
	}
	return rules
}

func prepareHierarchyFile(rf ruleFile, root string, opts HierarchyOptions) (LoadedInstruction, []string) {
	content := rf.content
	var warnings []string
	truncated := false
	if len(content) > MaxHierarchyFileBytes {
		snapped := truncateToUTF8Boundary(content, MaxHierarchyFileBytes)
		content = snapped + "\n[... hierarchy file truncated ...]\n"
		truncated = true
		// Report the post-snap prefix length: the bytes actually
		// emitted before the marker, not the nominal cap.
		warnings = append(warnings, fmt.Sprintf("hierarchy file %s truncated to %d bytes", rf.path, len(snapped)))
	}
	kind := "agents"
	if strings.Contains(filepath.ToSlash(rf.path), "/.reflect/rules/") {
		kind = "rule"
	}
	expanded := expandHierarchyImports(content, filepath.Dir(rf.path), root, opts.ApproveExternalImport, 0, map[string]bool{}, &warnings)
	return LoadedInstruction{Path: rf.path, Kind: kind, Content: expanded, Truncated: truncated, Paths: append([]string(nil), rf.patterns...)}, warnings
}

// --- frontmatter ----------------------------------------------------------

func hasFrontmatter(content string) bool {
	first, _ := firstLine(content)
	return strings.TrimSpace(first) == "---"
}

func firstLine(s string) (string, string) {
	s = strings.TrimPrefix(s, "\ufeff")
	if i := strings.Index(s, "\n"); i >= 0 {
		return strings.TrimRight(s[:i], "\r"), s[i+1:]
	}
	return s, ""
}

// parsePathsFrontmatter extracts a paths: declaration from a leading YAML
// frontmatter block. It returns the patterns, the body after the
// frontmatter block, and whether a paths key was present (scoped). Files
// without frontmatter, or frontmatter without the key, report scoped=false
// and the original content as body (backward compatible with AGENTS.md
// files that carry unrelated frontmatter such as description/globs/
// alwaysApply — those keys are deliberately NOT honored as scoping, since
// existing repos use globs: with always-apply semantics).
//
// Supported forms:
//
//	paths:
//	  - "src/**/*.go"
//	  - "*.md"
//	paths: ["src/**", "*.md"]
//	paths: "src/**/*.go"
func parsePathsFrontmatter(content string) (patterns []string, body string, scoped bool) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, content, false
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, content, false
	}
	body = strings.Join(lines[end+1:], "\n")
	inPaths := false
	for i := 1; i < end; i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if inPaths && strings.HasPrefix(trimmed, "- ") {
			if v := strings.Trim(strings.TrimSpace(trimmed[2:]), `"'`); v != "" {
				patterns = append(patterns, v)
			}
			continue
		}
		inPaths = false
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		if key != "paths" {
			continue
		}
		scoped = true
		value = strings.TrimSpace(value)
		if value == "" {
			inPaths = true
			continue
		}
		if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
			inner := strings.TrimSpace(value[1 : len(value)-1])
			if inner != "" {
				for _, part := range strings.Split(inner, ",") {
					if v := strings.Trim(strings.TrimSpace(part), `"'`); v != "" {
						patterns = append(patterns, v)
					}
				}
			}
			continue
		}
		if v := strings.Trim(value, `"'`); v != "" {
			patterns = append(patterns, v)
		}
	}
	if !scoped {
		return nil, content, false
	}
	return patterns, body, true
}

func pathsPatternsOf(content string) []string {
	patterns, _, _ := parsePathsFrontmatter(content)
	return patterns
}

// PrimaryAgentsMDPathScoped reports whether the AGENTS.md that the primary
// loader would pick for cwd carries a paths: declaration. Used by
// BuildDeferredContextWithDirs to keep scoped primaries out of the startup
// prompt (they load on demand instead).
func PrimaryAgentsMDPathScoped(cwd string) bool {
	p := primaryAgentsMDPath(cwd)
	if p == "" {
		return false
	}
	data, err := os.ReadFile(p) // #nosec G304 -- derived path, fixed filenames
	if err != nil {
		return false
	}
	_, _, scoped := parsePathsFrontmatter(string(data))
	return scoped
}

// primaryAgentsMDPath returns the instruction file the legacy
// single-file loader would pick for start: the closest ancestor level's
// file, resolved with the P0-2 findInstructionFileAt priority
// (AGENTS.md, ZERO.md, .zero/AGENTS.md, .agents/AGENTS.md fallback).
// P0-2 startup loads every level, but HierarchyForPath still needs the
// "primary" notion to decide scoped-primary delivery.
func primaryAgentsMDPath(start string) string {
	dir := start
	if dir == "" {
		dir, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for {
		if p, ok := findInstructionFileAt(dir); ok {
			return p
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// excludePathScopedInstructions drops paths:-scoped files from a P0-2
// startup load; they are delivered on demand via HierarchyForPath.
func excludePathScopedInstructions(files []LoadedInstruction) []LoadedInstruction {
	out := make([]LoadedInstruction, 0, len(files))
	for _, f := range files {
		if _, _, scoped := parsePathsFrontmatter(f.Content); scoped {
			continue
		}
		out = append(out, f)
	}
	return out
}

// startupInstructionPaths returns the absolute paths the startup prompt
// actually emits for cwd: the inventory's Startup set (unscoped, not
// dropped by the unified 32 KiB budget) — the same classification the
// prompt and /context inspector consume, so on-demand delivery can
// never re-deliver a file the startup prompt already included (or
// strand one it dropped).
func startupInstructionPaths(cwd string) map[string]bool {
	paths := map[string]bool{}
	for _, f := range LoadInstructionInventory(cwd).Startup {
		if f.Dropped {
			continue
		}
		paths[sameAbsKey(f.Path)] = true
	}
	return paths
}

func sameAbsKey(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return filepath.Clean(p)
}

// --- glob matching --------------------------------------------------------

func matchScopedPatterns(patterns []string, relSlash, base string) bool {
	for _, pattern := range patterns {
		if matchScopedPattern(pattern, relSlash, base) {
			return true
		}
	}
	return false
}

// matchScopedPattern matches one glob against a root-relative slash path.
// Convention: a pattern without "/" matches the basename at any depth; a
// pattern with "/" matches the root-relative path segment-wise, where "**"
// matches zero or more segments and a trailing "/" means everything below.
func matchScopedPattern(pattern, relSlash, base string) bool {
	pattern = strings.TrimSpace(pattern)
	pattern = strings.Trim(pattern, "\"'")
	pattern = strings.ReplaceAll(pattern, "\\", "/")
	pattern = strings.TrimPrefix(pattern, "./")
	pattern = strings.TrimPrefix(pattern, "/")
	if pattern == "" {
		return false
	}
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	if !strings.Contains(pattern, "/") {
		ok, err := path.Match(pattern, base)
		return err == nil && ok
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(relSlash, "/"))
}

func matchSegments(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return true
			}
			for skip := 0; skip <= len(name); skip++ {
				if matchSegments(pat[1:], name[skip:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], name[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		name = name[1:]
	}
	return len(name) == 0
}

// --- imports ----------------------------------------------------------------

// expandHierarchyImports expands `@import <path>` and bare `@<path>` lines
// in a hierarchy file body. Relative (in-root) and user-config imports are
// inlined; external imports need approve(absPath) == true, otherwise they
// are skipped with a warning (never a load failure). Missing files, cycles
// (recursion-stack detection), and depth beyond MaxImportDepth are skipped
// with warning markers.
func expandHierarchyImports(content, baseDir, root string, approve func(absPath string) bool, depth int, stack map[string]bool, warnings *[]string) string {
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		ref, ok := parseHierarchyImportLine(trimmed)
		if !ok {
			out = append(out, line)
			continue
		}
		if depth >= MaxImportDepth {
			marker := fmt.Sprintf("# [hierarchy] import skipped (depth exceeded): %s", ref)
			out = append(out, marker)
			*warnings = append(*warnings, fmt.Sprintf("import depth exceeded for %q", ref))
			continue
		}
		abs := ref
		if filepath.IsAbs(abs) {
			abs = filepath.Clean(abs)
		} else {
			abs = filepath.Clean(filepath.Join(baseDir, ref))
		}
		if absRoot, err := filepath.Abs(abs); err == nil {
			abs = absRoot
		}
		if stack[abs] {
			marker := fmt.Sprintf("# [hierarchy] import skipped (cycle): %s", ref)
			out = append(out, marker)
			*warnings = append(*warnings, fmt.Sprintf("import cycle detected for %q", ref))
			continue
		}
		if !importAllowed(abs, root, approve) {
			marker := fmt.Sprintf("# [hierarchy] import skipped (external, not approved): %s", ref)
			out = append(out, marker)
			*warnings = append(*warnings, fmt.Sprintf("external import denied: %s", abs))
			continue
		}
		data, err := os.ReadFile(abs) // #nosec G304 -- abs is classified in-root/user-dir or explicitly approved before reading
		if err != nil {
			marker := fmt.Sprintf("# [hierarchy] import skipped (missing): %s", ref)
			out = append(out, marker)
			*warnings = append(*warnings, fmt.Sprintf("import missing: %s", ref))
			continue
		}
		if len(data) > maxImportFileBytes {
			marker := fmt.Sprintf("# [hierarchy] import skipped (too large): %s", ref)
			out = append(out, marker)
			*warnings = append(*warnings, fmt.Sprintf("import too large: %s", ref))
			continue
		}
		stack[abs] = true
		expanded := expandHierarchyImports(string(data), filepath.Dir(abs), root, approve, depth+1, stack, warnings)
		delete(stack, abs)
		out = append(out, expanded)
	}
	return strings.Join(out, "\n")
}

func parseHierarchyImportLine(trimmed string) (string, bool) {
	if strings.HasPrefix(trimmed, "@import ") || strings.HasPrefix(trimmed, "@import\t") {
		ref := strings.TrimSpace(strings.TrimPrefix(trimmed, "@import"))
		if ref == "" || strings.ContainsAny(ref, " \t") {
			return "", false
		}
		return ref, true
	}
	return parseReferenceLine(trimmed)
}

func importAllowed(abs, root string, approve func(absPath string) bool) bool {
	if root != "" && within(root, abs) {
		return true
	}
	for _, dir := range userImportRoots() {
		if dir != "" && within(dir, abs) {
			return true
		}
	}
	if approve != nil {
		return approve(abs)
	}
	return false
}

func userImportRoots() []string {
	var roots []string
	if p := globalSettingsPath(); p != "" {
		if dir := filepath.Dir(p); dir != "" {
			roots = append(roots, dir)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		roots = append(roots, filepath.Join(home, ".reflect"))
	}
	return roots
}

// --- path helpers -----------------------------------------------------------

func hierarchyRoot(cwd, accessed string) string {
	for _, start := range []string{accessed, cwd} {
		if start == "" {
			continue
		}
		dir := start
		if info, err := os.Stat(dir); err == nil && !info.IsDir() {
			dir = filepath.Dir(dir)
		}
		if root := gitRoot(dir); root != "" {
			return root
		}
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		return abs
	}
	return cwd
}

func relToRootSlash(root, absPath string) string {
	rel, err := filepath.Rel(root, absPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Base(absPath)
	}
	return filepath.ToSlash(rel)
}

// ancestorDirs returns dirs from root down to dir (inclusive) when dir is
// within root; otherwise just dir itself.
func ancestorDirs(root, dir string) []string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if rootAbs, err := filepath.Abs(root); err == nil {
		root = rootAbs
	}
	if !within(root, dir) {
		return []string{dir}
	}
	var rev []string
	for d := dir; ; d = filepath.Dir(d) {
		rev = append(rev, d)
		if sameAbsPath(d, root) {
			break
		}
	}
	dirs := make([]string, len(rev))
	for i, d := range rev {
		dirs[len(rev)-1-i] = d
	}
	return dirs
}

func sameAbsPath(a, b string) bool {
	aa, errA := filepath.Abs(a)
	bb, errB := filepath.Abs(b)
	if errA == nil && errB == nil {
		a, b = aa, bb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
