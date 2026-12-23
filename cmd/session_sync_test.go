package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestSyncSessionFromPersistedSelection_FillsEmptySessionModel(t *testing.T) {
	reflectconfig.InvalidateConfigUICache()
	isolateCredentialHome(t)
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	t.Cleanup(func() {
		gateway.SetDefaultStore(nil)
		reflectconfig.InvalidateConfigUICache()
	})

	ctx := context.Background()
	_ = store.Set(ctx, gateway.AccountForEnv("OPENROUTER_API_KEY"), "sk-or-test-key-1234567890")
	reflectconfig.InvalidateConfigUICache()
	_ = reflectconfig.SetActiveProvider(ctx, "openrouter")
	_ = reflectconfig.SetActiveModel(ctx, "gpt-4o")

	sess := engine.NewSession("", "", "test", nil)
	syncSessionFromPersistedSelection(sess)

	if got := sess.Model(); got != "openai/gpt-4o" {
		t.Fatalf("model = %q, want openai/gpt-4o", got)
	}
	if got := sess.Provider(); got != "openrouter" {
		t.Fatalf("provider = %q, want openrouter", got)
	}
}

func TestEnsureSessionReadyForChat_UsesPersistedModel(t *testing.T) {
	reflectconfig.InvalidateConfigUICache()
	isolateCredentialHome(t)
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	t.Cleanup(func() {
		gateway.SetDefaultStore(nil)
		reflectconfig.InvalidateConfigUICache()
	})

	ctx := context.Background()
	_ = store.Set(ctx, gateway.AccountForEnv("OPENROUTER_API_KEY"), "sk-or-test-key-1234567890")
	reflectconfig.InvalidateConfigUICache()
	_ = reflectconfig.SetActiveProvider(ctx, "openrouter")
	_ = reflectconfig.SetActiveModel(ctx, "gpt-4o")

	m := &chatModel{session: engine.NewSession("", "", "test", nil)}
	if err := m.ensureSessionReadyForChat(); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(m.session.Model()) == "" {
		t.Fatal("expected session model after ensure")
	}
}

func TestEnsureSessionReadyForChat_NoModel(t *testing.T) {
	reflectconfig.InvalidateConfigUICache()
	isolateCredentialHome(t)
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	t.Cleanup(func() {
		gateway.SetDefaultStore(nil)
		reflectconfig.InvalidateConfigUICache()
	})

	ctx := context.Background()
	reflectconfig.InvalidateConfigUICache()
	_ = reflectconfig.ClearActiveSelection(ctx)

	m := &chatModel{session: engine.NewSession("", "", "test", nil)}
	if err := m.ensureSessionReadyForChat(); err == nil {
		t.Fatal("expected error when no model selected")
	}
}

func TestEnsureSessionReadyForChat_AppliesDeferredSystemContextOnce(t *testing.T) {
	reflectconfig.InvalidateConfigUICache()
	isolateCredentialHome(t)
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	t.Cleanup(func() {
		gateway.SetDefaultStore(nil)
		reflectconfig.InvalidateConfigUICache()
	})

	ctx := context.Background()
	_ = store.Set(ctx, gateway.AccountForEnv("OPENROUTER_API_KEY"), "sk-or-test-key-1234567890")
	reflectconfig.InvalidateConfigUICache()
	_ = reflectconfig.SetActiveProvider(ctx, "openrouter")
	_ = reflectconfig.SetActiveModel(ctx, "gpt-4o")

	m := &chatModel{
		session:                    engine.NewSession("", "", "base", nil),
		deferredSystemContext:      "deferred context",
		deferredSystemContextReady: true,
	}
	if err := m.ensureSessionReadyForChat(); err != nil {
		t.Fatal(err)
	}
	if !m.deferredSystemContextApplied {
		t.Fatal("expected deferred system context to be applied")
	}
	if got := m.session.Persistence().System(); strings.Count(got, "deferred context") != 1 {
		t.Fatalf("expected deferred context once in system prompt, got %q", got)
	}

	if err := m.ensureSessionReadyForChat(); err != nil {
		t.Fatal(err)
	}
	if got := m.session.Persistence().System(); strings.Count(got, "deferred context") != 1 {
		t.Fatalf("expected deferred context to stay deduplicated, got %q", got)
	}
}

// The guide promises both: the model of a custom provider is used when none is
// chosen, and --provider and --model choose one for this run.
func TestChatStartsWithTheModelOfTheUser(t *testing.T) {
	const providers = `{"custom_providers": [
		{"name": "box", "base_url": "http://127.0.0.1:1/v1", "model": "own"},
		{"name": "other", "base_url": "http://127.0.0.1:2/v1", "model": "saved"}]}`
	for _, tt := range []struct {
		name, provider, model string // flags
		saved                 bool
		want                  string
	}{
		{name: "nothing chosen", want: "box/own"},
		{name: "flags", provider: "other", model: "flag", want: "other/flag"},
		{name: "saved", saved: true, want: "other/saved"},
		{name: "flag and saved", model: "flag", saved: true, want: "other/flag"},
		{name: "provider flag and saved", provider: "box", saved: true, want: "box/own"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			emptyModelSetup(t)
			provider, model = tt.provider, tt.model
			t.Cleanup(func() { provider, model = "", "" })
			if err := os.WriteFile(storage.SettingsPath(), []byte(providers), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.saved {
				if err := errors.Join(reflectconfig.SetActiveProvider(t.Context(), "other"), reflectconfig.SetActiveModel(t.Context(), "saved")); err != nil {
					t.Fatal(err)
				}
			}

			m := &chatModel{settings: reflectconfig.LoadSettings()}
			m.session = newStartupReflectSession(startupSelection(m.settings), "", nil)
			for range 2 { // before and after the first message
				if got := m.session.Provider() + "/" + m.session.Model(); got != tt.want {
					t.Fatalf("the chat uses %s, want %s", got, tt.want)
				}
				if setup := activeModelSetup(m.settings, m.session); setup.NeedsSetup {
					t.Fatalf("the chat refuses the message: %+v", setup)
				}
				if err := m.ensureSessionReadyForChat(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestChatWithoutAnyModelChoosesNone(t *testing.T) {
	emptyModelSetup(t)
	settings := reflectconfig.Settings{}
	selection := startupSelection(settings)
	if selection.Provider != "" || selection.Model != "" {
		t.Errorf("selection %+v, although nothing is chosen", selection)
	}
	if !activeModelSetup(settings, newStartupReflectSession(selection, "", nil)).NeedsSetup {
		t.Error("the chat doesn't ask for a model")
	}
}

// emptyModelSetup starts without keys, providers and a chosen model.
func emptyModelSetup(t *testing.T) {
	t.Helper()
	isolateCredentialHome(t)
	storage.SetTestDirs(t, t.TempDir())
	if err := os.MkdirAll(filepath.Dir(storage.SettingsPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	gateway.SetDefaultStore(&gateway.MapStore{})
	reflectconfig.InvalidateConfigUICache()
	t.Cleanup(func() {
		gateway.SetDefaultStore(nil)
		reflectconfig.InvalidateConfigUICache()
	})
}
