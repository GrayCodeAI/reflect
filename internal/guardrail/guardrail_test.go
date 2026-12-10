package guardrail

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func tripOn(scope Scope, needle string) GuardrailFunc {
	return GuardrailFunc{
		GuardrailName:  "test-tripper",
		GuardrailScope: scope,
		Fn: func(_ context.Context, ev Event) error {
			if ev.Args != nil {
				if v, ok := ev.Args["command"].(string); ok && strings.Contains(v, needle) {
					return Trip("test-tripper", scope, "needle in args")
				}
				if needle != "" {
					return nil
				}
			}
			hay := ev.Prompt + ev.Output
			if needle != "" && !strings.Contains(hay, needle) {
				return nil
			}
			return Trip("test-tripper", scope, "needle matched")
		},
	}
}

func TestInputScopeTripBlocksPrompt(t *testing.T) {
	c := NewChain()
	c.Register(tripOn(ScopeInput, "forbidden"))
	if err := c.RunInput(context.Background(), "a forbidden prompt"); !IsTripwire(err) {
		t.Fatalf("input trip = %v, want TripwireError", err)
	}
	if err := c.RunInput(context.Background(), "a clean prompt"); err != nil {
		t.Fatalf("clean prompt blocked: %v", err)
	}
}

func TestToolScopeTripBlocksCall(t *testing.T) {
	c := NewChain()
	c.Register(tripOn(ScopeTool, "rm -rf"))
	err := c.RunTool(context.Background(), "Bash", "call-1", map[string]interface{}{"command": "rm -rf /tmp/x"})
	if !IsTripwire(err) || !errors.Is(err, ErrTripwire) {
		t.Fatalf("tool trip = %v, want typed tripwire", err)
	}
	var trip *TripwireError
	if !errors.As(err, &trip) || trip.Scope != ScopeTool || trip.Guardrail != "test-tripper" {
		t.Fatalf("trip = %+v", trip)
	}
	if err := c.RunTool(context.Background(), "Bash", "call-2", map[string]interface{}{"command": "ls"}); err != nil {
		t.Fatalf("clean tool call blocked: %v", err)
	}
}

func TestOutputScopeTripBlocksResult(t *testing.T) {
	c := NewChain()
	c.Register(tripOn(ScopeOutput, "secret"))
	if err := c.RunOutput(context.Background(), "Read", "c1", "the secret value", false); !IsTripwire(err) {
		t.Fatalf("output trip = %v, want TripwireError", err)
	}
	if err := c.RunOutput(context.Background(), "Read", "c2", "public", false); err != nil {
		t.Fatalf("clean output blocked: %v", err)
	}
}

func TestEmptyChainIsPassThrough(t *testing.T) {
	c := NewChain()
	if !c.Empty() {
		t.Fatal("new chain should be empty")
	}
	if err := c.RunInput(context.Background(), "anything"); err != nil {
		t.Fatalf("empty chain input: %v", err)
	}
	if err := c.RunTool(context.Background(), "Bash", "id", map[string]interface{}{"command": "rm -rf /"}); err != nil {
		t.Fatalf("empty chain tool: %v", err)
	}
	var nilChain *Chain
	if err := nilChain.RunOutput(context.Background(), "Read", "id", "x", false); err != nil {
		t.Fatalf("nil chain output: %v", err)
	}
}

func TestDisabledChainPassesEverything(t *testing.T) {
	c := NewChain()
	c.Register(tripOn(ScopeInput, ""))
	c.SetDisabled(true)
	if err := c.RunInput(context.Background(), "anything"); err != nil {
		t.Fatalf("disabled chain blocked: %v", err)
	}
}

func TestEnvOffDisablesChain(t *testing.T) {
	t.Setenv("REFLECT_GUARDRAILS", "off")
	c := NewChainFromEnv()
	if !c.Disabled() {
		t.Fatal("REFLECT_GUARDRAILS=off should disable the chain")
	}
	t.Setenv("REFLECT_GUARDRAILS", "1")
	if NewChainFromEnv().Disabled() {
		t.Fatal("REFLECT_GUARDRAILS=1 should keep the chain enabled")
	}
}

func TestPlainErrorIsWrappedAsTrip(t *testing.T) {
	c := NewChain()
	c.Register(GuardrailFunc{
		GuardrailName:  "plain",
		GuardrailScope: ScopeTool,
		Fn:             func(context.Context, Event) error { return errors.New("boom") },
	})
	err := c.RunTool(context.Background(), "Bash", "id", nil)
	if !IsTripwire(err) {
		t.Fatalf("plain error not wrapped as trip: %v", err)
	}
}

func TestScopeIsolation(t *testing.T) {
	c := NewChain()
	c.Register(tripOn(ScopeOutput, ""))
	// An output guardrail must not fire at the input or tool scopes.
	if err := c.RunInput(context.Background(), "x"); err != nil {
		t.Fatalf("output guardrail fired at input scope: %v", err)
	}
	if err := c.RunTool(context.Background(), "Read", "id", map[string]interface{}{}); err != nil {
		t.Fatalf("output guardrail fired at tool scope: %v", err)
	}
}
