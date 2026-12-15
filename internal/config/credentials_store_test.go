package config

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/zalando/go-keyring"
)

func TestRemoveStoredCredential_ByProvider(t *testing.T) {
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	t.Cleanup(func() { gateway.SetDefaultStore(nil) })

	ctx := context.Background()
	_ = store.Set(ctx, gateway.AccountForEnv("OPENROUTER_API_KEY"), "sk-or-test-key-1234567890")

	removed, err := RemoveStoredCredential(ctx, "openrouter")
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != "OPENROUTER_API_KEY" {
		t.Fatalf("removed = %v", removed)
	}
	if gateway.HasSecret(ctx, "OPENROUTER_API_KEY") {
		t.Fatal("key should be deleted")
	}
}

func TestRemoveStoredCredential_ByEnvVar(t *testing.T) {
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	t.Cleanup(func() { gateway.SetDefaultStore(nil) })

	ctx := context.Background()
	_ = store.Set(ctx, gateway.AccountForEnv("ANTHROPIC_API_KEY"), "sk-ant-test-key-1234567890")

	removed, err := RemoveStoredCredential(ctx, "ANTHROPIC_API_KEY")
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 {
		t.Fatalf("removed = %v", removed)
	}
}

func TestRemoveStoredCredential_NotFound(t *testing.T) {
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	t.Cleanup(func() { gateway.SetDefaultStore(nil) })

	_, err := RemoveStoredCredential(context.Background(), "openrouter")
	if err == nil || !strings.Contains(err.Error(), "no stored credential") {
		t.Fatalf("expected not found error, got %v", err)
	}
}

func TestFormatCredentialCLIStatus(t *testing.T) {
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	t.Cleanup(func() { gateway.SetDefaultStore(nil) })

	ctx := context.Background()
	_ = store.Set(ctx, gateway.AccountForEnv("OPENROUTER_API_KEY"), "sk-or-test-key-1234567890")

	out := FormatCredentialCLIStatus(ctx)
	if !strings.Contains(out, "Configured:") {
		t.Fatalf("expected configured section, got:\n%s", out)
	}
	if strings.Contains(out, "Keys stored:") {
		t.Fatal("should not show legacy key count")
	}
}

func TestCredentialStatusUsesReflectKeychainNamespace(t *testing.T) {
	// Run in a fresh process: the first keychain read is what exposed this bug.
	if os.Getenv("REFLECT_CREDENTIAL_STATUS_TEST_CHILD") != "1" {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(self, "-test.run=^TestCredentialStatusUsesReflectKeychainNamespace$")
		cmd.Env = append(os.Environ(), "REFLECT_CREDENTIAL_STATUS_TEST_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("credential status subprocess: %v\n%s", err, out)
		}
		return
	}

	keyring.MockInit()
	gateway.SetDefaultStore(nil)
	InvalidateConfigUICache()
	if err := keyring.Set("reflect", "anthropic_api_key", "sk-ant-test-key-1234567890"); err != nil {
		t.Fatal(err)
	}
	out := FormatCredentialCLIStatus(context.Background())
	if !strings.Contains(out, "Configured: anthropic") {
		t.Fatalf("Reflect key was hidden by credential status: %s", out)
	}
}

func TestMaskCredentialSecret(t *testing.T) {
	tests := []struct {
		name   string
		secret string
		want   string
	}{
		{"empty", "", "••••••••"},
		{"whitespace only", "   ", "••••••••"},
		{"short all bullets", "abcd1234", "••••••••"},
		{"long shows only last 4", "sk-ant-api03-secretvalue", "••••••••alue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maskCredentialSecret(tt.secret); got != tt.want {
				t.Errorf("maskCredentialSecret(%q) = %q, want %q", tt.secret, got, tt.want)
			}
		})
	}
	long := maskCredentialSecret("sk-proj-1234567890abcdef")
	if strings.Contains(long, "sk-p") {
		t.Errorf("mask leaks key prefix: %q", long)
	}
}

// The last-4-bytes tail of the mask must not tear a multi-byte rune.
func TestMaskCredentialSecretAstralTailStaysValidUTF8(t *testing.T) {
	got := maskCredentialSecret(strings.Repeat("a", 10) + "\U0001F680" + "b")
	if !utf8.ValidString(got) {
		t.Fatalf("masked secret is not valid UTF-8: %q", got)
	}
	if got != "••••••••b" {
		t.Fatalf("mask = %q, want last visible byte only", got)
	}
}

func TestPersistAPIKeyAndSaveCredentialRejectMalformedKey(t *testing.T) {
	ctx := context.Background()
	if err := PersistAPIKey(ctx, "OPENAI_API_KEY", "sk-bad\r\nnewline"); err == nil {
		t.Fatal("expected PersistAPIKey to reject newline key before touching store")
	}
	if err := SaveCredential(ctx, CredentialInference{ProviderID: "openai"}, "sk-non-ascii-\u2603"); err == nil {
		t.Fatal("expected SaveCredential to reject non-ASCII key")
	}
	if summary := HostEnvironmentSummary(ctx); summary == "" {
		t.Fatal("expected non-empty HostEnvironmentSummary")
	}
}
