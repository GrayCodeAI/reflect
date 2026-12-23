package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/intelligence/skillcurator"
	"github.com/GrayCodeAI/reflect/internal/plugin"
)

type SkillTool struct{}

func (SkillTool) Name() string      { return "Skill" }
func (SkillTool) Aliases() []string { return []string{"skill"} }
func (SkillTool) Description() string {
	return "Load instructions from a local Reflect skill. Use without a skill name to list available skills."
}

// SkillInput is the typed input for SkillTool.
type SkillInput struct {
	Skill string `json:"skill"`
	// Ref optionally names a references/ file to load as L2 content
	// (progressive disclosure level 2) instead of the full SKILL.md.
	Ref string `json:"ref,omitempty"`
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (SkillTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"skill": {Type: "string", Description: "Skill name to load"},
			"ref":   {Type: "string", Description: "Optional references/ filename to load on demand (L2 disclosure) instead of the full SKILL.md body"},
		},
	}
}

func (SkillTool) Parameters() map[string]interface{} {
	return skillSchema.ToJSONSchema()
}

// skillSchema is the single source of truth for Skill's input schema.
var skillSchema = SkillTool{}.Schema()

func (SkillTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	// Empty input lists available skills; only decode when present.
	var p SkillInput
	if len(input) > 0 {
		var err error
		p, err = DecodeInput[SkillInput]("Skill", input)
		if err != nil {
			return "", err
		}
	}

	cwd, err := workspaceDir(ctx)
	if err != nil {
		return "", err
	}
	if p.Skill == "" {
		allSkills, err := plugin.DefaultRegistry.List(ctx, cwd)
		if err != nil {
			return "", err
		}
		var modelSkills []plugin.SkillEntry
		for _, s := range allSkills {
			if s.Invocation.IsModelInvocable() {
				modelSkills = append(modelSkills, s)
			}
		}

		if len(modelSkills) == 0 {
			return "No skills found in Reflect user state, .agents/skills, or .codex/skills.", nil
		}
		sort.Slice(modelSkills, func(i, j int) bool { return modelSkills[i].Name < modelSkills[j].Name })
		var b strings.Builder
		b.WriteString("Available skills (L0: name + description; load full instructions by name):\n")
		for _, s := range modelSkills {
			b.WriteString("- ")
			b.WriteString(s.Name)
			if s.Description != "" {
				b.WriteString(": ")
				b.WriteString(s.Description)
			}
			b.WriteString("\n")
		}
		return strings.TrimSpace(b.String()), nil
	}

	entry, err := plugin.DefaultRegistry.Get(ctx, cwd, p.Skill)
	if err != nil {
		return "", err
	}
	if !entry.Invocation.IsModelInvocable() {
		return "", fmt.Errorf("skill %q is not invocable by the model (policy restricted)", p.Skill)
	}

	// L2: load a references/ file on demand instead of the full body.
	if strings.TrimSpace(p.Ref) != "" {
		return loadSkillRef(entry, p.Ref)
	}

	// Canonical rendering (port of renderSkillContent)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# Skill: %s", entry.Name))
	if entry.Provider != "" {
		sb.WriteString(fmt.Sprintf(" (Provider: %s)", entry.Provider))
	}
	sb.WriteString("\n")
	if entry.ResourceBase != "" {
		sb.WriteString(fmt.Sprintf("Resource Base: %s\n", entry.ResourceBase))
	}
	if entry.Path != "" {
		sb.WriteString(fmt.Sprintf("Source: %s\n", entry.Path))
	}
	sb.WriteString("\n")
	sb.WriteString(entry.Content)
	// Best-effort skill-usage recording for the curator (default-on;
	// REFLECT_SKILL_CURATOR=0|false|no|off disables). Never interrupts
	// skill execution.
	if skillCuratorRecordingEnabled() {
		skillcurator.RecordSkillUsage(p.Skill)
	}
	return sb.String(), nil
}

// skillCuratorRecordingEnabled reports whether Skill-tool invocations
// record usage for the curator. Default ON, mirroring the repo's
// default-on env-bool convention (CompactionTombstoneEnabled): unset,
// empty, and unrecognised values record; only the explicit opt-out
// spellings REFLECT_SKILL_CURATOR=0|false|no|off (case-insensitive)
// skip. The former opt-in spellings (1|true|yes|on) remain accepted via
// the default. Recording stays the same cheap, bounded, best-effort
// state-file write it was under opt-in.
func skillCuratorRecordingEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("REFLECT_SKILL_CURATOR"))) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// loadSkillRef loads an L2 references/ file for a resolved skill.
// The ref is confined to its base filename under <skill>/references/
// so a model-supplied ref cannot escape the skill directory.
func loadSkillRef(entry *plugin.SkillEntry, ref string) (string, error) {
	base := filepath.Base(strings.TrimSpace(ref))
	if base == "." || base == ".." || base == "" || strings.Contains(base, "..") {
		return "", fmt.Errorf("skill %q: invalid ref %q", entry.Name, ref)
	}
	if entry.ResourceBase == "" {
		return "", fmt.Errorf("skill %q has no resource base for references", entry.Name)
	}
	refDir := filepath.Join(entry.ResourceBase, "references")
	path := filepath.Join(refDir, base) // #nosec G304 -- base-confined under the skill's references dir
	data, err := os.ReadFile(path)
	if err != nil {
		available := listRefFiles(refDir)
		if len(available) > 0 {
			return "", fmt.Errorf("skill %q reference %q not found (available: %s)", entry.Name, base, strings.Join(available, ", "))
		}
		return "", fmt.Errorf("skill %q reference %q not found", entry.Name, base)
	}
	return fmt.Sprintf("# Skill: %s reference: %s\n\n%s", entry.Name, base, string(data)), nil
}

func listRefFiles(refDir string) []string {
	entries, err := os.ReadDir(refDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}
