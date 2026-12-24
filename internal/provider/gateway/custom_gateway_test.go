package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/types"
)

// Declaring "tools" once made Relay refuse every chat with the provider,
// because the undeclared streaming counted as unsupported.
func TestCustomProviderToolsSettingRestrictsOnlyTools(t *testing.T) {
	t.Setenv("RELAY_STATE_DIR", t.TempDir())
	previous := DefaultStore()
	SetDefaultStore(&MapStore{})
	t.Cleanup(func() { SetDefaultStore(previous) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()

	yes, no := true, false
	tools := []types.RelayTool{{Name: "Read", Description: "reads", Parameters: map[string]any{"type": "object"}}}
	for _, tc := range []struct {
		name     string
		declared *bool
		opts     types.ChatOptions
		refused  bool
	}{
		{"unknown", nil, types.ChatOptions{Tools: tools}, false},
		{"supported", &yes, types.ChatOptions{Tools: tools}, false},
		{"supported, with reasoning", &yes, types.ChatOptions{Tools: tools, ReasoningEffort: "high"}, false},
		{"unsupported, chat only", &no, types.ChatOptions{}, false},
		{"unsupported", &no, types.ChatOptions{Tools: tools}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := New(t.Context(), []CustomProviderConfig{{Name: "private", BaseURL: server.URL, Model: "m", Tools: tc.declared}})
			if err != nil {
				t.Fatal(err)
			}
			tc.opts.Provider, tc.opts.Model, tc.opts.Stream, tc.opts.MaxTokens = "private", "m", true, 64
			result, err := g.ChatClient().StreamChatContinue(t.Context(), []types.RelayMessage{{Role: "user", Content: "hello"}}, tc.opts, types.ContinuationConfig{})
			var text, failure string
			if err != nil {
				failure = err.Error()
			} else {
				for ev := range result.Events {
					text += ev.Content
					failure += ev.Error
				}
			}
			if refused := strings.Contains(failure, "does not satisfy requested capabilities"); refused != tc.refused {
				t.Fatalf("refused = %v, want %v (%s)", refused, tc.refused, failure)
			}
			if !tc.refused && text != "hi" {
				t.Fatalf("answer = %q, failure = %q", text, failure)
			}
		})
	}
}
