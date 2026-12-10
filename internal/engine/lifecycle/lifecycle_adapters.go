package lifecycle

import (
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/intelligence/memory"
	"github.com/GrayCodeAI/reflect/internal/plugin"
)

// EvolvingMemoryAdapter bridges memory.EvolvingMemory to the EvolvingMemoryInterface.
type EvolvingMemoryAdapter struct {
	EM *memory.EvolvingMemory
}

func (a *EvolvingMemoryAdapter) Learn(pattern, lesson string) error {
	if a.EM == nil {
		return fmt.Errorf("evolving memory: not configured")
	}
	a.EM.Learn(pattern, lesson, "session_lifecycle")
	// Persist immediately: sessions run in short-lived processes and an
	// unsaved guideline is lost forever at exit. Save is a small JSON write;
	// the error is surfaced rather than swallowed.
	return a.EM.Save()
}

func (a *EvolvingMemoryAdapter) Retrieve(query string) []string {
	if a.EM == nil {
		return nil
	}
	guidelines := a.EM.Retrieve(query, 5)
	var out []string
	for _, g := range guidelines {
		out = append(out, g.Lesson)
	}
	return out
}

func (a *EvolvingMemoryAdapter) Format() string {
	if a.EM == nil {
		return ""
	}
	return a.EM.Format(5)
}

// SkillDistillerAdapter bridges memory.SkillDistiller to SkillStoreInterface.
//
// Distill always persists through plugin.SaveNewSkillGated with
// RequireApproval: lint-clean + approved skills become active, every
// other outcome (deny, approver error, no approver, lint failure,
// oversize) is quarantined as an inert draft and returned as an
// error for the lifecycle aggregator. Approving is the caller's seam:
// back Approve with an interactive prompt or an engine ApprovalGate
// ConfirmFn. Store, when set, runs only after gated activation.
type SkillDistillerAdapter struct {
	SD      *memory.SkillDistiller
	Chat    func(prompt string) (string, error)
	Approve plugin.SkillApprovalFunc
	Store   func(skill *memory.DistilledSkill) error
	Search  func(query string) ([]*memory.DistilledSkill, error)
}

// Distill implements SkillStoreInterface.Distill.
func (a *SkillDistillerAdapter) Distill(goal string, steps []string, outcome string) error {
	if a.SD == nil {
		return fmt.Errorf("skill distiller: not configured")
	}
	if a.Chat == nil {
		return fmt.Errorf("skill distiller: chat function not configured (refusing to persist ungated)")
	}
	prompt := a.SD.BuildSkillPrompt(goal, steps, nil, outcome)
	resp, err := a.Chat(prompt)
	if err != nil {
		return fmt.Errorf("skill distiller chat: %w", err)
	}
	skill, err := a.SD.ParseSkill(resp)
	if err != nil {
		return fmt.Errorf("parse distilled skill: %w", err)
	}
	name := plugin.SanitizeSkillName(skill.Name)
	if name == "" {
		return fmt.Errorf("distilled skill name %q is not usable as a skill directory", skill.Name)
	}
	content := distilledSkillMarkdown(name, skill)
	result, err := plugin.SaveNewSkillGated(name, content, plugin.SkillGateOptions{
		Approve:         a.Approve,
		RequireApproval: true,
		Source:          "distiller",
	})
	if err != nil {
		if result.Quarantined {
			return fmt.Errorf("%w (draft: %s)", err, result.Path)
		}
		return err
	}
	if a.Store != nil {
		return a.Store(skill)
	}
	return nil
}

// Retrieve implements SkillStoreInterface.Retrieve via the optional
// Search hook; without one there is nothing to retrieve.
func (a *SkillDistillerAdapter) Retrieve(query string) []string {
	if a.Search == nil {
		return nil
	}
	skills, err := a.Search(query)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range skills {
		out = append(out, s.Name+": "+s.Description)
	}
	return out
}

func distilledSkillMarkdown(name string, skill *memory.DistilledSkill) string {
	var b strings.Builder
	b.WriteString("---\nname: ")
	b.WriteString(name)
	b.WriteString("\ndescription: ")
	b.WriteString(strings.Join(strings.Fields(skill.Description), " "))
	b.WriteString("\nversion: \"1.0.0\"\n---\n\n# ")
	b.WriteString(name)
	b.WriteString("\n")
	if len(skill.Steps) > 0 {
		b.WriteString("\n## Workflow\n")
		for i, step := range skill.Steps {
			fmt.Fprintf(&b, "%d. %s\n", i+1, step)
		}
	}
	if len(skill.Patterns) > 0 {
		b.WriteString("\n## Patterns\n")
		for _, p := range skill.Patterns {
			b.WriteString("- ")
			b.WriteString(p)
			b.WriteString("\n")
		}
	}
	if len(skill.Tools) > 0 {
		b.WriteString("\nTools: ")
		b.WriteString(strings.Join(skill.Tools, ", "))
		b.WriteString("\n")
	}
	return b.String()
}
