package engine

import (
	"context"
	"fmt"
	"slices"

	"github.com/GrayCodeAI/reflect/internal/tool"
)

// ChildPersona selects execution providers and narrows the inherited tool policy.
// Close releases any borrowed invocation services when its turn ends.
type ChildPersona struct {
	Model, Loop       *HarnessPlugin
	Preset, Prompt    string
	Allow, Exclude    []string
	ReadOnly, NoTools bool
	Close             func() error
}

type ChildPersonaResolver func(context.Context, string) (ChildPersona, error)

func (s *Session) SetChildPersonaResolver(resolve ChildPersonaResolver) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.childPersona = resolve
}

func (s *Session) resolvePersona(ctx context.Context, name string) (ChildPersona, error) {
	if name == "" {
		return ChildPersona{}, nil
	}
	s.mu.RLock()
	resolve := s.childPersona
	s.mu.RUnlock()
	if resolve == nil {
		return ChildPersona{}, fmt.Errorf("no persona registry configured for %q", name)
	}
	return resolve(ctx, name)
}

func (p ChildPersona) filter(registry *tool.Registry) *tool.Registry {
	var allowed []string
	if !p.NoTools {
		for _, candidate := range registry.PrimaryTools() {
			name := candidate.Name()
			if (p.Allow == nil || slices.Contains(p.Allow, name)) && !slices.Contains(p.Exclude, name) {
				allowed = append(allowed, name)
			}
		}
	}
	return registry.Filter(allowed)
}
