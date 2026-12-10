package engine

import (
	"github.com/GrayCodeAI/reflect/internal/guardrail"
)

// RegisterGuardrail adds a named host guardrail (input, tool, or output
// scope) to this session. Guardrails are middleware, not model-callable
// tools: registration is host code only, a trip aborts the turn with a
// typed guardrail.TripwireError, and no guardrail can loosen the
// permission engine's governance/never-allow/destructive gates — the
// layers are independent and both must pass.
func (s *Session) RegisterGuardrail(g guardrail.Guardrail) {
	if s == nil || s.Tools() == nil {
		return
	}
	s.Tools().RegisterGuardrail(g)
}

// Guardrails returns the session's guardrail chain.
func (s *Session) Guardrails() *guardrail.Chain {
	if s == nil || s.Tools() == nil {
		return guardrail.NewChain()
	}
	return s.Tools().Guardrails()
}
