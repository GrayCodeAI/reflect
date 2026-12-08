package lifecycle

import (
	"fmt"

	"github.com/GrayCodeAI/reflect/internal/intelligence/memory"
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
type SkillDistillerAdapter struct {
	SD     *memory.SkillDistiller
	Chat   func(prompt string) (string, error)
	Store  func(skill *memory.DistilledSkill) error
	Search func(query string) ([]*memory.DistilledSkill, error)
}
