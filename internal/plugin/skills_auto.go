package plugin

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

// SkillSource tracks where an installed skill came from.
type SkillSource struct {
	Repo        string `json:"repo,omitempty"`
	Ref         string `json:"ref,omitempty"`
	InstalledAt string `json:"installed_at,omitempty"`
}

// SmartSkill is a skill that can be auto-invoked based on file paths or user
// prompt context. Follows the Agent Skills spec (agentskills.io).
type SmartSkill struct {
	Name          string
	Description   string   // used for auto-matching against user prompts
	Paths         []string // glob patterns that trigger this skill
	Content       string   // skill prompt content (body of SKILL.md)
	AutoInvoke    bool     // if true, model can trigger without user /command
	Compatibility string   // environment requirements (per spec)
	AllowedTools  string   // pre-approved tools, space-separated (per spec)
	Version       string   // semver for update tracking
	Author        string   // skill author
	License       string   // license identifier (MIT, Apache-2.0, etc.)
	Category      string   // engineering, ops, testing, security, devtools, workflow
	Tags          []string // discovery tags
	Agents        []string // cross-agent compatibility (reflect, claude-code, etc.)
	Source        SkillSource
	Invoke        string   // namespaced invocation pattern (e.g. "/vendor:skill")
	Refs          []string // declared @ref() references in SKILL.md
	RefDir        string   // path to references/ directory
	Chain         SkillChain
}

// SkillChain declares relationships between skills.
type SkillChain struct {
	After     []string // skills that should run before this one
	Before    []string // skills to suggest after this one completes
	Conflicts []string // skills that cannot be active simultaneously
	Enhances  []string // skills that work well together (advisory)
}

// LoadSmartSkills scans the given directories for SKILL.md files with YAML
// frontmatter and returns the parsed skills.
//
// Frontmatter format:
//
//	---
//	name: api-review
//	description: Reviews API endpoints for consistency
//	paths: ["src/api/**", "routes/**"]
//	auto-invoke: true
//	---
func LoadSmartSkills(dirs []string) []SmartSkill {
	var skills []SmartSkill
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			if skill, ok := readSmartSkill(filepath.Join(dir, e.Name())); ok {
				skills = append(skills, skill)
			}
		}
	}
	return skills
}

func readSmartSkill(dir string) (SmartSkill, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return SmartSkill{}, false
	}
	skill := parseSmartSkill(string(data))
	if skill.Name == "" {
		skill.Name = filepath.Base(dir)
	}
	refDir := filepath.Join(dir, "references")
	if info, err := os.Stat(refDir); err == nil && info.IsDir() {
		skill.RefDir = refDir
	}
	return skill, true
}

// AvailableSmartSkills combines standalone skills with enabled package
// contributions. Package manifests can restrict the eligible skill directories.
func AvailableSmartSkills(cwd string) []SmartSkill {
	skills := LoadSmartSkills(skillDirsForProject(cwd))
	seen := make(map[string]bool, len(skills))
	for _, skill := range skills {
		seen[skill.Name] = true
	}
	for _, pkg := range InstalledComponents(cwd) {
		for _, dir := range pkg.Skills {
			if skill, ok := readSmartSkill(dir); ok && !seen[skill.Name] {
				seen[skill.Name] = true
				skills = append(skills, skill)
			}
		}
	}
	return skills
}

// parseSmartSkill parses a SKILL.md file with YAML frontmatter.
func parseSmartSkill(content string) SmartSkill {
	var skill SmartSkill

	// Split frontmatter from body.
	content = strings.TrimSpace(content)
	if !strings.HasPrefix(content, "---") {
		skill.Content = content
		return skill
	}

	// Find the closing ---
	rest := content[3:]
	idx := strings.Index(rest, "---")
	if idx < 0 {
		skill.Content = content
		return skill
	}

	frontmatter := rest[:idx]
	body := strings.TrimSpace(rest[idx+3:])
	skill.Content = body

	// Simple line-by-line YAML parsing (avoids external dependency).
	for _, line := range strings.Split(frontmatter, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, val, ok := parseYAMLLine(line)
		if !ok {
			continue
		}
		switch key {
		case "name":
			skill.Name = val
		case "description":
			skill.Description = val
		case "auto-invoke", "auto_invoke":
			skill.AutoInvoke = val == "true"
		case "paths":
			skill.Paths = parseYAMLStringArray(val)
		case "compatibility":
			skill.Compatibility = val
		case "allowed-tools", "allowed_tools":
			skill.AllowedTools = val
		case "version":
			skill.Version = val
		case "author":
			skill.Author = val
		case "license":
			skill.License = val
		case "category":
			skill.Category = val
		case "tags":
			skill.Tags = parseYAMLStringArray(val)
		case "agents":
			skill.Agents = parseYAMLStringArray(val)
		case "source-repo", "source_repo":
			skill.Source.Repo = val
		case "source-installed-at", "source_installed_at":
			skill.Source.InstalledAt = val
		case "source-ref", "source_ref":
			skill.Source.Ref = val
		case "invoke":
			skill.Invoke = val
		case "chain-after", "chain_after":
			skill.Chain.After = parseYAMLStringArray(val)
		case "chain-before", "chain_before":
			skill.Chain.Before = parseYAMLStringArray(val)
		case "chain-conflicts", "chain_conflicts":
			skill.Chain.Conflicts = parseYAMLStringArray(val)
		case "chain-enhances", "chain_enhances":
			skill.Chain.Enhances = parseYAMLStringArray(val)
		}
	}

	// Extract @ref() declarations from content
	skill.Refs = extractRefs(skill.Content)

	return skill
}

// extractRefs finds all @ref(filename.md) patterns in content.
func extractRefs(content string) []string {
	var refs []string
	for _, line := range strings.Split(content, "\n") {
		for {
			idx := strings.Index(line, "@ref(")
			if idx < 0 {
				break
			}
			end := strings.Index(line[idx:], ")")
			if end < 0 {
				break
			}
			ref := line[idx+5 : idx+end]
			refs = append(refs, ref)
			line = line[idx+end+1:]
		}
	}
	return refs
}

// LoadRef loads a reference document on-demand from the skill's references/ dir.
func (s *SmartSkill) LoadRef(name string) (string, error) {
	if s.RefDir == "" {
		return "", os.ErrNotExist
	}
	// Restrict to the base filename to prevent escaping the references/ dir.
	data, err := os.ReadFile(filepath.Join(s.RefDir, filepath.Base(name))) // #nosec G304 -- name is constrained to its base filename, confined to s.RefDir
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// parseYAMLLine splits "key: value" and returns (key, value, true).
func parseYAMLLine(line string) (string, string, bool) {
	idx := strings.Index(line, ":")
	if idx < 0 {
		return "", "", false
	}
	key := strings.TrimSpace(line[:idx])
	val := strings.TrimSpace(line[idx+1:])
	return key, val, true
}

// parseYAMLStringArray parses a JSON-ish array: ["a", "b", "c"].
func parseYAMLStringArray(s string) []string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	var result []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.Trim(p, `"'`)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}

// ResolveChainConflicts checks if activating a skill conflicts with already-active skills.
func ResolveChainConflicts(candidate SmartSkill, active map[string]SmartSkill) []string {
	var conflicts []string
	for name, a := range active {
		for _, c := range candidate.Chain.Conflicts {
			if name == c {
				conflicts = append(conflicts, name)
			}
		}
		for _, c := range a.Chain.Conflicts {
			if candidate.Name == c {
				conflicts = append(conflicts, name)
			}
		}
	}
	return conflicts
}

// MatchSkillsByPath returns skills whose Paths glob patterns match activePath.
func MatchSkillsByPath(skills []SmartSkill, activePath string) []SmartSkill {
	var matched []SmartSkill
	for _, skill := range skills {
		for _, pattern := range skill.Paths {
			ok, _ := filepath.Match(pattern, activePath)
			if ok {
				matched = append(matched, skill)
				break
			}
			// Also try matching just the base name for simple patterns.
			ok, _ = filepath.Match(pattern, filepath.Base(activePath))
			if ok {
				matched = append(matched, skill)
				break
			}
		}
	}
	return matched
}

// MatchSkillsByContext returns skills whose Description keywords appear in the
// user prompt. Uses simple case-insensitive word overlap.
func MatchSkillsByContext(skills []SmartSkill, userPrompt string) []SmartSkill {
	promptLower := strings.ToLower(userPrompt)
	promptWords := strings.Fields(promptLower)

	var matched []SmartSkill
	for _, skill := range skills {
		if skill.Description == "" {
			continue
		}
		descWords := strings.Fields(strings.ToLower(skill.Description))
		if hasWordOverlap(promptWords, descWords) {
			matched = append(matched, skill)
		}
	}
	return matched
}

// hasWordOverlap returns true if at least one non-trivial word from b appears in a.
func hasWordOverlap(a, b []string) bool {
	set := make(map[string]bool, len(a))
	for _, w := range a {
		if len(w) > 3 { // skip short/common words
			set[w] = true
		}
	}
	for _, w := range b {
		if len(w) > 3 && set[w] {
			return true
		}
	}
	return false
}

// FormatSkillsForPrompt formats matched skills into text suitable for
// injection into the system prompt.
func FormatSkillsForPrompt(skills []SmartSkill) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Available Skills\n\n")
	for _, s := range skills {
		b.WriteString("### ")
		b.WriteString(s.Name)
		b.WriteString("\n")
		if s.Description != "" {
			b.WriteString(s.Description)
			b.WriteString("\n")
		}
		if s.Content != "" {
			b.WriteString("\n")
			b.WriteString(s.Content)
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// DefaultSkillsL0TokenBudget bounds the L0 listing in
// FormatSkillsCompactBudgeted. Progressive disclosure levels
// (P1-7/G22): L0 name + description always in prompt context; L1
// full SKILL.md body via the Skill tool; L2 references/ files on
// demand via Skill ref / LoadRef. Skills that do not fit the L0
// budget are counted and reported explicitly in the listing — the
// budget never silently drops a skill without saying so.
const DefaultSkillsL0TokenBudget = 1024

const skillsL0Header = "## Available Skills\n\n" +
	"Use the Skill tool to load a skill's full instructions (add \"ref\" for a references/ file).\n\n"

// EstimateSkillTokens is the same rough rune/4 estimate used by the
// memory store budget, exported for disclosure accounting.
func EstimateSkillTokens(text string) int {
	n := len([]rune(text))
	if n == 0 {
		return 0
	}
	return (n + 3) / 4
}

// FormatSkillsCompact returns the L0 budgeted listing (names +
// descriptions only, no bodies).
func FormatSkillsCompact(skills []SmartSkill) string {
	out, _ := FormatSkillsCompactBudgeted(skills, DefaultSkillsL0TokenBudget)
	return out
}

// FormatSkillsCompactBudgeted renders the L0 listing within
// budgetTokens (<=0 means the default budget). It returns the text
// and the number of skills omitted because the budget ran out; the
// text itself states the omission so the model never assumes the
// listing is complete when it is not.
func FormatSkillsCompactBudgeted(skills []SmartSkill, budgetTokens int) (string, int) {
	if len(skills) == 0 {
		return "", 0
	}
	if budgetTokens <= 0 {
		budgetTokens = DefaultSkillsL0TokenBudget
	}
	var b strings.Builder
	b.WriteString(skillsL0Header)
	used := EstimateSkillTokens(skillsL0Header)
	omitted := 0
	for i, s := range skills {
		line := "- **" + s.Name + "**: " + s.Description + "\n"
		cost := EstimateSkillTokens(line)
		if used+cost > budgetTokens {
			omitted = len(skills) - i
			break
		}
		b.WriteString(line)
		used += cost
	}
	if omitted > 0 {
		b.WriteString("+ ")
		b.WriteString(strconv.Itoa(omitted))
		b.WriteString(" more skill(s) not listed (L0 token budget exhausted). ")
		b.WriteString("Load a known skill by name with the Skill tool, or ")
		b.WriteString("raise the budget via FormatSkillsCompactBudgeted.\n")
	}
	return b.String(), omitted
}

// ParseSmartSkillPublic is the exported version of parseSmartSkill.
func ParseSmartSkillPublic(content string) SmartSkill {
	return parseSmartSkill(content)
}

// DefaultSkillDirs returns Reflect's official skill directories to scan for SKILL.md files.
// User-scoped: ~/.reflect/skills/
// Project-scoped (trust-gated): ./.reflect/skills/, ./.zero/skills/, ./skills/
func DefaultSkillDirs() []string { return skillDirsForProject("") }

func skillDirsForProject(cwd string) []string {
	var dirs []string

	// User-scoped skills (~/.reflect/skills).
	dirs = append(dirs, filepath.Join(storage.StateDir(), "skills"))

	// Project-scoped skills (trust-gated: ./.reflect/skills, ./.zero/skills, ./skills).
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if cwd != "" {
		projectReflectDirs := []string{
			filepath.Join(cwd, ".reflect", "skills"),
			filepath.Join(cwd, ".zero", "skills"),
			filepath.Join(cwd, "skills"),
		}
		for _, p := range projectReflectDirs {
			if err := trust.AllowLoadPath(p); err == nil {
				dirs = append(dirs, p)
			}
		}
	}
	return dirs
}
