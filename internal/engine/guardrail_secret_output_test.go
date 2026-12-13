package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/guardrail"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// secretOutputTool returns a GitHub-token-shaped string, which the
// OutputRedactor patterns flag as a secret.
type secretOutputTool struct{}

func (secretOutputTool) Name() string        { return "Read" }
func (secretOutputTool) Description() string { return "test secret read" }
func (secretOutputTool) Parameters() map[string]interface{} {
	return map[string]interface{}{"type": "object", "properties": map[string]interface{}{"id": map[string]interface{}{"type": "integer"}}}
}

func (secretOutputTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	return "leaked " + secretTokenFixture(), nil
}

func secretTokenFixture() string {
	return "ghp_" + strings.Repeat("A", 36)
}

func setGuardrailSecretEnv(t *testing.T, secret, master string) {
	t.Helper()
	t.Setenv(SecretOutputGuardrailEnv, secret)
	t.Setenv("REFLECT_GUARDRAILS", master)
}

// Off by default: unset or any non-"1" value registers nothing and
// the chain stays the empty pass-through.
func TestGuardrailSecretOutputOffByDefault(t *testing.T) {
	for _, v := range []string{"", "0", "true", "yes", "2"} {
		setGuardrailSecretEnv(t, v, "")
		if secretOutputGuardrailEnvEnabled() {
			t.Fatalf("env %q: secret-output guardrail enabled, want off (only \"1\" enables)", v)
		}
		svc := NewToolService(nil)
		chain := svc.Guardrails()
		if !chain.Empty() || chain.Len() != 0 {
			t.Fatalf("env %q: chain len = %d, want empty (no production registrant by default)", v, chain.Len())
		}
		if chain.Disabled() {
			t.Fatalf("env %q: chain disabled, want enabled-but-empty", v)
		}
		if err := chain.RunOutput(context.Background(), "Read", "c1", secretTokenFixture(), false); err != nil {
			t.Fatalf("env %q: secret output tripped a default-off chain: %v", v, err)
		}
	}
}

// Env on: a secret-pattern output trips with a typed TripwireError
// (whose text never embeds the secret), clean output passes, and a
// known env-secret value trips too.
func TestGuardrailSecretOutputEnvOn(t *testing.T) {
	t.Run("pattern secret trips clean passes", func(t *testing.T) {
		setGuardrailSecretEnv(t, "1", "")
		svc := NewToolService(nil)
		chain := svc.Guardrails()
		if chain.Empty() || chain.Len() != 1 || chain.Disabled() {
			t.Fatalf("env-on chain = len %d disabled %v, want one enabled guardrail", chain.Len(), chain.Disabled())
		}
		if err := chain.RunOutput(context.Background(), "Read", "c1", "ordinary tool output, result-7", false); err != nil {
			t.Fatalf("clean output tripped: %v", err)
		}
		secret := secretTokenFixture()
		err := chain.RunOutput(context.Background(), "Read", "c1", "leaked "+secret+" here", false)
		if !guardrail.IsTripwire(err) {
			t.Fatalf("secret output err = %v, want TripwireError", err)
		}
		var trip *guardrail.TripwireError
		if !errors.As(err, &trip) {
			t.Fatalf("secret output err %T is not a *TripwireError", err)
		}
		if trip.Guardrail != "secret-output" || trip.Scope != guardrail.ScopeOutput {
			t.Fatalf("trip = %+v, want secret-output/output scope", trip)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "ghp_") {
			t.Fatalf("trip error must not embed the secret, got %q", err.Error())
		}
	})

	t.Run("known env secret trips", func(t *testing.T) {
		setGuardrailSecretEnv(t, "1", "")
		t.Setenv("GITHUB_TOKEN", "envsecret-value-123456")
		svc := NewToolService(nil)
		err := svc.Guardrails().RunOutput(context.Background(), "Bash", "c2", "echo envsecret-value-123456", false)
		if !guardrail.IsTripwire(err) {
			t.Fatalf("known env secret err = %v, want TripwireError", err)
		}
		if err := svc.Guardrails().RunOutput(context.Background(), "Bash", "c2", "echo nothing sensitive", false); err != nil {
			t.Fatalf("clean output after env-secret registration tripped: %v", err)
		}
	})

	t.Run("trimmed 1 enables", func(t *testing.T) {
		setGuardrailSecretEnv(t, " 1 ", "")
		if !secretOutputGuardrailEnvEnabled() {
			t.Fatalf("trimmed \"1\" must enable, following the repo env convention")
		}
		if NewToolService(nil).Guardrails().Len() != 1 {
			t.Fatalf("trimmed \"1\" must register the guardrail")
		}
	})
}

// REFLECT_GUARDRAILS=off is the master kill switch: it overrides the
// secret-output opt-in entirely (disabled chain, nothing registered).
func TestGuardrailSecretOutputMasterOffOverrides(t *testing.T) {
	setGuardrailSecretEnv(t, "1", "off")
	svc := NewToolService(nil)
	chain := svc.Guardrails()
	if !chain.Disabled() {
		t.Fatalf("master-off chain must be disabled")
	}
	if chain.Len() != 0 {
		t.Fatalf("master-off chain len = %d, want no registrant (master kill wins)", chain.Len())
	}
	if err := chain.RunOutput(context.Background(), "Read", "c1", secretTokenFixture(), false); err != nil {
		t.Fatalf("master-off chain tripped: %v", err)
	}
}

// End to end through tool execution: with the env on, a tool whose
// output contains a secret fails the call with the typed tripwire
// and the secret never reaches the result; clean output executes
// normally.
func TestGuardrailSecretOutputToolExecution(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())

	t.Run("secret output aborts the call", func(t *testing.T) {
		setGuardrailSecretEnv(t, "1", "")
		sess := NewSession("test", "test", "system", tool.NewRegistry(secretOutputTool{}))
		sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
		ch := make(chan StreamEvent, 8)
		results := sess.Tools().ExecuteAll(context.Background(),
			[]types.ToolCall{{ID: "r1", Name: "Read", Arguments: map[string]interface{}{"id": 7}}}, ch, 0, "")
		if len(results) != 1 || !results[0].isErr {
			t.Fatalf("secret-output trip did not fail the call: %#v", results)
		}
		if !guardrail.IsTripwire(results[0].err) {
			t.Fatalf("call err = %v, want TripwireError", results[0].err)
		}
		if strings.Contains(results[0].output, secretTokenFixture()) {
			t.Fatalf("secret reached the tool result despite the trip: %q", results[0].output)
		}
	})

	t.Run("clean output passes", func(t *testing.T) {
		setGuardrailSecretEnv(t, "1", "")
		sess := NewSession("test", "test", "system", tool.NewRegistry(orderedReadTool{}))
		sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
		ch := make(chan StreamEvent, 8)
		results := sess.Tools().ExecuteAll(context.Background(),
			[]types.ToolCall{{ID: "r1", Name: "Read", Arguments: map[string]interface{}{"id": 7}}}, ch, 0, "")
		if len(results) != 1 || results[0].isErr || !strings.Contains(results[0].output, "result-7") {
			t.Fatalf("clean call must execute normally with env on: %#v", results)
		}
	})

	t.Run("master off passes secret output", func(t *testing.T) {
		setGuardrailSecretEnv(t, "1", "off")
		sess := NewSession("test", "test", "system", tool.NewRegistry(secretOutputTool{}))
		sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
		ch := make(chan StreamEvent, 8)
		results := sess.Tools().ExecuteAll(context.Background(),
			[]types.ToolCall{{ID: "r1", Name: "Read", Arguments: map[string]interface{}{"id": 7}}}, ch, 0, "")
		if len(results) != 1 {
			t.Fatalf("results = %#v, want one call", results)
		}
		if guardrail.IsTripwire(results[0].err) {
			t.Fatalf("master-off call tripped: %v", results[0].err)
		}
		if results[0].isErr {
			t.Fatalf("master-off call must not fail from the guardrail: %#v", results[0])
		}
	})
}
