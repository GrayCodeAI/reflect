package engine

import (
	"context"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/guardrail"
)

// SecretOutputGuardrailEnv enables the built-in secret-output
// guardrail when set to "1". It is OFF by default (unset, empty, or any
// other value registers nothing): enabling it is an explicit product
// opt-in to defense-in-depth abort semantics on top of the output
// redactor, which already neutralizes model-bound output. When enabled,
// legitimate tool output that merely contains token-shaped strings —
// a `.env` fixture, an example credential in docs, a test fixture —
// trips the guardrail and aborts the turn, so expect false positives
// in secret-adjacent work. REFLECT_GUARDRAILS=off remains the master
// kill switch and overrides this env.
const SecretOutputGuardrailEnv = "REFLECT_GUARDRAIL_SECRET_OUTPUT"

// secretOutputGuardrailName is the registered name of the built-in
// secret-output guardrail.
const secretOutputGuardrailName = "secret-output"

// secretOutputGuardrailEnvEnabled reports whether
// REFLECT_GUARDRAIL_SECRET_OUTPUT enables the guardrail, following the
// repo's numeric env convention: trimmed value exactly "1".
func secretOutputGuardrailEnvEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(SecretOutputGuardrailEnv)), "1")
}

// newGuardrailChainFromEnv builds the chain used by ToolService: the
// env-aware chain (REFLECT_GUARDRAILS=off disables it) plus, when
// REFLECT_GUARDRAIL_SECRET_OUTPUT=1 and the master kill switch is not
// set, the built-in secret-output guardrail. With neither env set the
// result is the empty pass-through chain production shipped with.
func newGuardrailChainFromEnv() *guardrail.Chain {
	chain := guardrail.NewChainFromEnv()
	registerSecretOutputGuardrail(chain)
	return chain
}

// registerSecretOutputGuardrail adds the built-in output-scope
// secret guardrail to chain when the opt-in env is set. A disabled
// chain (REFLECT_GUARDRAILS=off) gets no registrant, so the master
// kill switch wins even when the opt-in env is set. The check runs
// against a per-service safety.OutputRedactor with env secrets
// registered at construction time; a trip is a typed
// guardrail.TripwireError with a generic reason that never embeds
// the output (or the secret) itself.
func registerSecretOutputGuardrail(chain *guardrail.Chain) {
	if chain == nil || guardrail.EnvGuardrailsDisabled() {
		return
	}
	if !secretOutputGuardrailEnvEnabled() {
		return
	}
	redactor := safety.NewOutputRedactor()
	redactor.RegisterEnvSecrets()
	chain.Register(guardrail.GuardrailFunc{
		GuardrailName:  secretOutputGuardrailName,
		GuardrailScope: guardrail.ScopeOutput,
		Fn: func(_ context.Context, ev guardrail.Event) error {
			if ev.Output == "" || redactor.IsClean(ev.Output) {
				return nil
			}
			return guardrail.Trip(secretOutputGuardrailName, guardrail.ScopeOutput,
				"tool output contains a detected secret")
		},
	})
}
