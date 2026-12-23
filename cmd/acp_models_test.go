package cmd

import (
	"slices"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/provider/gateway"
)

func TestACPClientsAreOfferedUsableModels(t *testing.T) {
	isolateCredentialHome(t)
	gateway.SetDefaultStore(&gateway.MapStore{})
	t.Cleanup(func() { gateway.SetDefaultStore(nil) })
	yes, no := true, false
	models := acpModels{reflectconfig.Settings{CustomProviders: []reflectconfig.CustomProviderConfig{
		{Name: "my-box", BaseURL: "http://127.0.0.1:1/v1", Model: "team/coder"},
		{Name: "with-tools", BaseURL: "http://127.0.0.1:1/v1", Model: "coder", Tools: &yes},
		{Name: "chat-only", BaseURL: "http://127.0.0.1:1/v1", Model: "talker", Tools: &no},
		{Name: "no-key", BaseURL: "https://models.example/v1", Model: "coder", APIKeyEnv: "NO_KEY_API_KEY"},
	}}}
	list, err := models.Models(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range list {
		got = append(got, m.Provider+"/"+m.ID+" "+m.Description)
	}
	slices.Sort(got)
	if want := []string{"my_box/team/coder price unknown", "with_tools/coder price unknown"}; !slices.Equal(got, want) {
		t.Fatalf("offered %q, want %q", got, want)
	}

	sess := engine.NewSessionWithClient(engine.NewMockClientForTest(), "with-tools", "coder", "", nil, true)
	if err := models.Use(sess, "my_box", "team/coder"); err != nil || sess.Provider() != "my_box" || sess.Model() != "team/coder" {
		t.Fatalf("session uses %s/%s, %v", sess.Provider(), sess.Model(), err)
	}
	if err := models.Use(sess, "openai", "gpt-5"); err == nil || sess.Provider() != "my_box" {
		t.Fatalf("switched to a provider without a key: %s, %v", sess.Provider(), err)
	}
}

func TestDescribeModel(t *testing.T) {
	for want, m := range map[string]reflectconfig.EngineModel{
		"200k context · $3 in, $15 out per 1M tokens": {ContextWindow: 200_000, PriceKnown: true, InputPricePer1M: 3, OutputPricePer1M: 15},
		"free":                       {PriceKnown: true},
		"8k context · price unknown": {ContextWindow: 8_000},
	} {
		if got := describeModel(m); got != want {
			t.Errorf("described as %q, want %q", got, want)
		}
	}
}
