package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/harness/profile"
)

func TestE2BShellProfileAndPolicy(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_SANDBOX", "")
	t.Setenv("E2B_API_KEY", "")
	rows := []profile.Slot{{ID: "shell", Kind: "shell", Plugin: "shell.settings"}}
	alternatives := []profile.Provider{{Name: "shell.e2b", Kind: "shell", Validate: validateE2BShell}}
	resolve := func(raw string) (profile.Plan, error) {
		return profile.Resolve(rows, alternatives, []profile.Layer{{Plugins: []profile.Binding{{ID: "shell", Plugin: "shell.e2b", Config: json.RawMessage(raw)}}}})
	}
	for _, raw := range []string{`{"remote_cwd":"relative"}`, `{"api_key":"inline-secret"}`, `{"timeout_seconds":-1}`} {
		if _, err := resolve(raw); err == nil {
			t.Errorf("invalid config accepted: %s", raw)
		}
	}
	p, err := resolve(`{"remote_cwd":"/srv/project","timeout_seconds":31}`)
	if err != nil {
		t.Fatal(err)
	}
	bash, err := profileShell(p)
	if err != nil || !bash.IsolatedRemote || !strings.Contains(bash.Description(), "remote") {
		t.Fatalf("cloud shell binding: %v", err)
	}
	input := json.RawMessage(`{"command":"pwd"}`)
	if _, err := bash.Execute(t.Context(), input); err == nil || !strings.Contains(err.Error(), "E2B_API_KEY") {
		t.Fatalf("unconfigured cloud shell: %v", err)
	}
	t.Setenv("REFLECT_SANDBOX", "docker")
	if _, err := bash.Execute(t.Context(), input); err == nil || !strings.Contains(err.Error(), "local sandbox") {
		t.Fatalf("conflicting local policy: %v", err)
	}
}
