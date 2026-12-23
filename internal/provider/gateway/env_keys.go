package gateway

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	relayengine "github.com/GrayCodeAI/relay/engine"
)

// EnvKeysVar set to 1 does the same as the option --env-keys, for programs
// that start Reflect.
const EnvKeysVar = "REFLECT_ENV_KEYS"

// UseEnvironmentKeys lets this process take provider keys, such as
// OPENAI_API_KEY, from the environment before it looks in the keychain.
// Without it they are ignored: a key that is set for another program must not
// pay for what Reflect does.
func UseEnvironmentKeys() {
	declareReflectIdentity()
	store := relayengine.DefaultStore()
	if _, already := store.(environmentStore); !already {
		relayengine.SetDefaultStore(environmentStore{store})
	}
}

// secretStore is the interface of Relay's credential stores.
type secretStore interface {
	Set(ctx context.Context, account, secret string) error
	Get(ctx context.Context, account string) (string, error)
	Delete(ctx context.Context, account string) error
}

type environmentStore struct{ secretStore }

func (s environmentStore) Get(ctx context.Context, account string) (string, error) {
	for _, variable := range os.Environ() {
		name, value, _ := strings.Cut(variable, "=")
		if value = strings.TrimSpace(value); value != "" && relayengine.AccountForEnv(name) == account {
			return value, nil
		}
	}
	return s.secretStore.Get(ctx, account)
}

// UnusedEnvironmentKeys returns the variables that hold the key of a provider
// which has none in the keychain.
func UnusedEnvironmentKeys(ctx context.Context, credentials CredentialManager) []string {
	var unused []string
	for _, provider := range credentials.CredentialProviders(ctx) {
		if provider.EnvVar == "" || !provider.RequiresKey || strings.TrimSpace(os.Getenv(provider.EnvVar)) == "" || slices.Contains(unused, provider.EnvVar) {
			continue
		}
		if status, err := credentials.CredentialStatus(ctx, provider.ProviderID); err == nil && !status.Configured {
			unused = append(unused, provider.EnvVar)
		}
	}
	return unused
}

// explainMissingKey adds the way out to an error about a missing key when
// there is one in the environment.
func (p *engineProvider) explainMissingKey(ctx context.Context, err error) error {
	var failed *relayengine.Error
	if err == nil || !strings.Contains(err.Error(), "no deployment credentials configured") &&
		(!errors.As(err, &failed) || failed.Code != relayengine.ErrorCredentialMissing) {
		return err
	}
	if hint := UnusedKeysHint(UnusedEnvironmentKeys(ctx, p)); hint != "" {
		return hintedError{err, hint}
	}
	return err
}

// hintedError is an error that also says what to do about it. The hint isn't a
// link of its own in the chain, which would print the reason twice.
type hintedError struct {
	error
	hint string
}

func (e hintedError) Error() string { return e.error.Error() + ". " + e.hint }

func (e hintedError) As(target any) bool { return errors.As(e.error, target) }

func (e hintedError) Is(target error) bool { return errors.Is(e.error, target) }

// UnusedKeysHint says how to use the keys that UnusedEnvironmentKeys found, or
// is empty.
func UnusedKeysHint(unused []string) string {
	if len(unused) == 0 {
		return ""
	}
	return fmt.Sprintf("Keys in the environment that are not used: %s. Start Reflect with --env-keys or %s=1 to use them, or save one with reflect login.",
		strings.Join(unused, ", "), EnvKeysVar)
}
