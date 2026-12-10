// Package guardrail implements named host-side guardrail scopes (input /
// tool / output) as middleware around the agent turn.
//
// A Guardrail is host code, not a model call: Check receives the exact
// prompt, tool call, or tool output at the scope boundary and either passes
// (nil) or trips. A trip aborts the turn with a typed *TripwireError; it is
// never downgraded to a model-visible tool error the model could retry
// around.
//
// The chain is additive to the existing permission gates (governance
// ceiling, never-allow, destructive hard-deny, PreToolUse hooks). It does
// not replace them and cannot loosen them: registering a guardrail only
// ever adds a check. Tool-scope checks run inside ToolService.ExecuteOne,
// the single execution choke point for built-in, plugin, and MCP tools, so
// no tool class bypasses them.
//
// Decision (P1-2): the chain is ON by default as a pass-through. With no
// guardrails registered the checks are zero-cost (one nil/empty test).
// Registration is in-process host API (Session.RegisterGuardrail), not a
// model-callable surface. REFLECT_GUARDRAILS=off disables the whole layer
// via NewChainFromEnv (emergency escape hatch); any other value, including
// unset, keeps it enabled.
package guardrail

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

// Scope identifies which boundary a guardrail observes.
type Scope string

const (
	ScopeInput  Scope = "input"
	ScopeTool   Scope = "tool"
	ScopeOutput Scope = "output"
)

// EnvOffValue disables guardrails when REFLECT_GUARDRAILS has this value.
const EnvOffValue = "off"

// Event is the data presented to a guardrail at its scope boundary. Only
// the fields relevant to the scope are populated.
type Event struct {
	Scope      Scope
	ToolName   string
	ToolCallID string
	// Prompt is set for ScopeInput (the user's turn text).
	Prompt string
	// Args is set for ScopeTool (the exact tool arguments).
	Args map[string]interface{}
	// Output is set for ScopeOutput (the raw tool result).
	Output  string
	IsError bool
}

// Guardrail is one named host check at one scope.
type Guardrail interface {
	Name() string
	Scope() Scope
	// Check returns nil to pass, or a *TripwireError (see Trip) to abort.
	Check(ctx context.Context, ev Event) error
}

// GuardrailFunc adapts a plain func to a Guardrail.
type GuardrailFunc struct {
	GuardrailName  string
	GuardrailScope Scope
	Fn             func(ctx context.Context, ev Event) error
}

func (g GuardrailFunc) Name() string { return g.GuardrailName }
func (g GuardrailFunc) Scope() Scope { return g.GuardrailScope }
func (g GuardrailFunc) Check(ctx context.Context, ev Event) error {
	if g.Fn == nil {
		return nil
	}
	return g.Fn(ctx, ev)
}

// ErrTripwire is matched by errors.Is for every guardrail trip.
var ErrTripwire = errors.New("guardrail tripwire")

// TripwireError aborts the turn. It is the typed error hosts and tests
// match on (errors.As / errors.Is against ErrTripwire).
type TripwireError struct {
	Guardrail string
	Scope     Scope
	Reason    string
}

func (e *TripwireError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("guardrail %q (%s) tripped: %s", e.Guardrail, e.Scope, e.Reason)
	}
	return fmt.Sprintf("guardrail %q (%s) tripped", e.Guardrail, e.Scope)
}

func (e *TripwireError) Is(target error) bool { return target == ErrTripwire }

// Trip builds a TripwireError for the guardrail that detected the trip.
func Trip(name string, scope Scope, reason string) error {
	return &TripwireError{Guardrail: name, Scope: scope, Reason: reason}
}

// IsTripwire reports whether err is (or wraps) a guardrail trip.
func IsTripwire(err error) bool {
	var t *TripwireError
	return errors.As(err, &t)
}

// Chain is an ordered set of registered guardrails. The zero value is an
// empty pass-through chain. Safe for concurrent use.
type Chain struct {
	mu       sync.RWMutex
	guards   []Guardrail
	disabled bool
}

// NewChain returns an enabled, empty chain.
func NewChain() *Chain { return &Chain{} }

// NewChainFromEnv returns a chain disabled when REFLECT_GUARDRAILS=off
// (case-insensitive); enabled otherwise, including when unset.
func NewChainFromEnv() *Chain {
	return &Chain{disabled: EnvGuardrailsDisabled()}
}

// EnvGuardrailsDisabled reports the REFLECT_GUARDRAILS=off escape hatch.
func EnvGuardrailsDisabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("REFLECT_GUARDRAILS")), EnvOffValue)
}

// SetDisabled turns the whole layer off/on. A disabled chain passes every
// scope without invoking registered guardrails.
func (c *Chain) SetDisabled(disabled bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.disabled = disabled
}

// Disabled reports whether the chain is switched off.
func (c *Chain) Disabled() bool {
	if c == nil {
		return true
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.disabled
}

// Register adds a guardrail. Nil guardrails and unnamed guardrails are
// ignored so a partially wired host cannot install a silent no-op trip.
func (c *Chain) Register(g Guardrail) {
	if c == nil || g == nil {
		return
	}
	if strings.TrimSpace(g.Name()) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.guards = append(c.guards, g)
}

// Len returns the number of registered guardrails.
func (c *Chain) Len() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.guards)
}

// Empty reports whether no guardrail is registered (the zero-cost path).
func (c *Chain) Empty() bool { return c == nil || c.Len() == 0 }

// RunInput checks prompt at the input scope.
func (c *Chain) RunInput(ctx context.Context, prompt string) error {
	return c.run(ctx, Event{Scope: ScopeInput, Prompt: prompt})
}

// RunTool checks a tool call at the tool scope, before execution.
func (c *Chain) RunTool(ctx context.Context, toolName, toolCallID string, args map[string]interface{}) error {
	return c.run(ctx, Event{Scope: ScopeTool, ToolName: toolName, ToolCallID: toolCallID, Args: args})
}

// RunOutput checks a tool result at the output scope, before it reaches
// the model or the transcript.
func (c *Chain) RunOutput(ctx context.Context, toolName, toolCallID, output string, isErr bool) error {
	return c.run(ctx, Event{Scope: ScopeOutput, ToolName: toolName, ToolCallID: toolCallID, Output: output, IsError: isErr})
}

func (c *Chain) run(ctx context.Context, ev Event) error {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	if c.disabled || len(c.guards) == 0 {
		c.mu.RUnlock()
		return nil
	}
	guards := make([]Guardrail, len(c.guards))
	copy(guards, c.guards)
	c.mu.RUnlock()

	for _, g := range guards {
		if g.Scope() != ev.Scope {
			continue
		}
		if err := g.Check(ctx, ev); err != nil {
			var t *TripwireError
			if errors.As(err, &t) {
				return err
			}
			return Trip(g.Name(), ev.Scope, err.Error())
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}
