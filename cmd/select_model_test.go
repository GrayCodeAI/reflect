package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/catalogtest"
	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
)

// ollamaWith serves the list of an Ollama that has the given models.
func ollamaWith(t *testing.T, models ...string) (address string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"` + strings.Join(models, `"},{"name":"`) + `"}]}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"capabilities":["completion","tools"],"model_info":{"test.context_length":32768}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL + "/v1"
}

// setUpProviders gives this test keys for OpenAI and Anthropic, of which the
// user has chosen OpenAI, and a server of their own.
func setUpProviders(t *testing.T) reflectconfig.Settings {
	t.Helper()
	isolateCredentialHome(t)
	catalogtest.Install(t) // asking Ollama for its models changes the list
	store := &gateway.MapStore{}
	gateway.SetDefaultStore(store)
	reflectconfig.InvalidateConfigUICache()
	t.Cleanup(func() {
		gateway.SetDefaultStore(nil)
		reflectconfig.InvalidateConfigUICache()
	})
	for _, name := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY"} {
		if err := store.Set(t.Context(), gateway.AccountForEnv(name), "synthetic-key-1234567890-abcdef"); err != nil {
			t.Fatal(err)
		}
	}
	if err := reflectconfig.SetActiveProvider(t.Context(), "openai"); err != nil {
		t.Fatal(err)
	}
	if err := reflectconfig.SetActiveModel(t.Context(), "gpt-4o"); err != nil {
		t.Fatal(err)
	}
	return reflectconfig.Settings{CustomProviders: []reflectconfig.CustomProviderConfig{
		{Name: "my-box", BaseURL: "http://127.0.0.1:9/v1", Model: "own-model"},
	}}
}

// A model named for one run is used, with the provider that has it, whatever
// else is chosen.
func TestANamedModelIsUsed(t *testing.T) {
	settings := setUpProviders(t)
	t.Setenv("OLLAMA_BASE_URL", ollamaWith(t, "local-coder:latest", "local-coder:70b"))
	reflectconfig.UseOllama(t.Context())
	t.Cleanup(func() { provider = "" })
	for _, test := range []struct{ provider, model, wantProvider, wantModel string }{
		{"", "", "openai", "openai/gpt-4o"},
		{"", "gpt-4o-mini", "openai", "openai/gpt-4o-mini"},
		{"", "openai/gpt-4o-mini", "openai", "openai/gpt-4o-mini"},
		{"", "claude-sonnet-4-6", "anthropic", "anthropic/claude-sonnet-4-6"},
		{"", "anthropic/claude-sonnet-4-6", "anthropic", "anthropic/claude-sonnet-4-6"},
		{"anthropic", "claude-sonnet-4-6", "anthropic", "anthropic/claude-sonnet-4-6"},
		{"", "own-model", "my_box", "own-model"},
		{"my-box", "", "my_box", "own-model"},
		{"my-box", "not-listed", "my_box", "not-listed"},
		{"", "nobody-has-this", "openai", "nobody-has-this"},
		{"", "local-coder", "ollama", "ollama/local-coder:latest"},
		{"", "local-coder:70b", "ollama", "ollama/local-coder:70b"},
		{"", "ollama/local-coder", "ollama", "ollama/local-coder:latest"},
		{"ollama", "local-coder", "ollama", "ollama/local-coder:latest"},
	} {
		provider = test.provider
		sess, err := newConfiguredReflectSessionFactory(settings, nil)(t.TempDir(), "", test.model)
		if err != nil {
			t.Errorf("--provider %q --model %q: %v", test.provider, test.model, err)
			continue
		}
		if sess.Provider() != test.wantProvider || sess.Model() != test.wantModel {
			t.Errorf("--provider %q --model %q runs with %s of %s, want %s of %s", test.provider, test.model, sess.Model(), sess.Provider(), test.wantModel, test.wantProvider)
		}
	}
}

// Ollama needs no key, so naming it is all it takes. If it can't answer, the
// message says what to do.
func TestOllamaWorksWithoutSettingItUp(t *testing.T) {
	settings := setUpProviders(t)
	t.Setenv("OLLAMA_BASE_URL", ollamaWith(t, "local-coder:latest"))
	t.Cleanup(func() { provider = "" })
	provider = "ollama"
	for model, want := range map[string]string{
		"local-coder": "",
		"":            "",
		"missing":     `ollama has no model called "missing". Get it with: ollama pull missing`,
	} {
		sess, err := newConfiguredReflectSessionFactory(settings, nil)(t.TempDir(), "", model)
		if want != "" {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("model %q: got %v, want %q", model, err, want)
			}
			continue
		}
		if err != nil {
			t.Errorf("model %q: %v", model, err)
		} else if sess.Provider() != "ollama" || sess.Model() != "ollama/local-coder:latest" {
			t.Errorf("model %q runs with %s of %s", model, sess.Model(), sess.Provider())
		}
	}
}
