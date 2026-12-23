package gateway

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/types"
	relayengine "github.com/GrayCodeAI/relay/engine"
)

func TestEnvironmentKeysAreUsedOnlyWhenAsked(t *testing.T) {
	previous := DefaultStore()
	t.Cleanup(func() { SetDefaultStore(previous) })
	keychain := &MapStore{}
	SetDefaultStore(keychain)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RELAY_STATE_DIR", home)
	catalog := filepath.Join(home, "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema_version": "model-catalog/v1",
		"generated_at": "2026-01-01T00:00:00Z", "stale_after": "2099-01-01T00:00:00Z",
		"providers": {"openai": {"id": "openai", "name": "OpenAI"}},
		"api_protocols": {"openai-chat-completions": {"id": "openai-chat-completions", "name": "Chat"}},
		"deployments": {"openai-direct": {"id": "openai-direct", "name": "OpenAI", "provider_id": "openai",
			"api_protocol_id": "openai-chat-completions", "adapter_constructor": "openai", "native_model_id_source": "catalog_known"}},
		"models": {"openai/gpt-4o": {"id": "openai/gpt-4o", "provider_id": "openai", "name": "GPT-4o"}},
		"offerings": [{"id": "openai-direct:gpt-4o", "canonical_model_id": "openai/gpt-4o",
			"deployment_id": "openai-direct", "native_model_id": "gpt-4o", "pricing": {"status": "unknown"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELAY_MODEL_CATALOG_PATH", catalog)
	for _, name := range []string{"ANTHROPIC_API_KEY", "GEMINI_API_KEY", "FIREWORKS_API_KEY", "XAI_API_KEY"} {
		t.Setenv(name, "")
	}
	t.Setenv("OPENAI_API_KEY", "sk-from-the-environment-000000000000000000")
	t.Setenv("mixedCase_key", "from the environment")
	ctx := context.Background()

	gateway, err := New(ctx, []CustomProviderConfig{{Name: "box", BaseURL: "http://127.0.0.1:1/v1", APIKeyEnv: "mixedCase_key"}})
	if err != nil {
		t.Fatal(err)
	}
	configured := func(provider string) bool {
		t.Helper()
		status, err := gateway.CredentialStatus(ctx, provider)
		if err != nil {
			t.Fatal(err)
		}
		return status.Configured
	}
	if configured("openai") || configured("box") {
		t.Error("a key from the environment is used without asking")
	}
	if got := UnusedEnvironmentKeys(ctx, gateway); !slices.Contains(got, "OPENAI_API_KEY") || !slices.Contains(got, "mixedCase_key") || len(got) != 2 {
		t.Errorf("unused keys are %q", got)
	}
	_, err = gateway.ChatClient().Chat(ctx, []types.RelayMessage{{Role: "user", Content: "hello"}}, types.ChatOptions{Provider: "openai", Model: "gpt-4o"})
	if err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") || !strings.Contains(err.Error(), "--env-keys") || strings.Contains(err.Error(), "sk-from") {
		t.Errorf("a request without a key fails with %v", err)
	}
	if text := relayengine.ErrorChain(err); strings.Count(text, "no deployment credentials") != 1 {
		t.Errorf("the reason is not there once: %s", text)
	}
	var failed *relayengine.Error
	if !errors.As(err, &failed) {
		t.Errorf("%v no longer is an error of Relay", err)
	}

	UseEnvironmentKeys()
	UseEnvironmentKeys() // changes nothing
	gateway, err = New(ctx, []CustomProviderConfig{{Name: "box", BaseURL: "http://127.0.0.1:1/v1", APIKeyEnv: "mixedCase_key"}})
	if err != nil {
		t.Fatal(err)
	}
	if !configured("openai") || !configured("box") || configured("anthropic") {
		t.Error("the keys in the environment are not used")
	}
	if got := UnusedEnvironmentKeys(ctx, gateway); len(got) != 0 {
		t.Errorf("unused keys are %q", got)
	}
	// The keychain still counts, but after the environment.
	for name, key := range map[string]string{"OPENAI_API_KEY": "sk-saved-0000000000000000000000000000000", "ANTHROPIC_API_KEY": "sk-ant-saved-00000000000000000000000000"} {
		if err := keychain.Set(ctx, AccountForEnv(name), key); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{"OPENAI_API_KEY": "sk-from", "ANTHROPIC_API_KEY": "sk-ant-saved"} {
		if got, err := DefaultStore().Get(ctx, AccountForEnv(name)); err != nil || !strings.HasPrefix(got, want) {
			t.Errorf("%s is %q (%v), want %s…", name, got, err, want)
		}
	}
}
