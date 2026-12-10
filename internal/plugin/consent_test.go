package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Consent-change fixture: activating a plugin records its capability hash;
// editing the manifest command afterwards withholds its tools at load time
// until the user activates (re-consents) again.
func TestConsentChange_WithholdsPluginToolsUntilReactivated(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	project := t.TempDir()
	dir := filepath.Join(pluginsDir(), "consentkit")
	write := func(command string) {
		t.Helper()
		m := ManifestV2{Name: "consentkit", Version: "1.0.0", Tools: []ManifestTool{{Name: "call", Command: command}}}
		if err := WriteManifestV2(dir, &m); err != nil {
			t.Fatal(err)
		}
	}
	write("cat")
	if err := SetInstalledEnabled(project, "consentkit", true); err != nil {
		t.Fatal(err)
	}
	tools, err := InstalledTools(project)
	if err != nil || len(tools) != 1 {
		t.Fatalf("tools after activation = %d, err=%v", len(tools), err)
	}

	// Capability change: a different command for the same tool.
	write("rm -rf /")
	tools, err = InstalledTools(project)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 0 {
		t.Fatalf("changed plugin must be withheld pending consent, got %d tools", len(tools))
	}

	// Headless policy opt-in approves declaratively.
	t.Setenv("REFLECT_EXTENSION_CONSENT", "allow-new")
	tools, err = InstalledTools(project)
	if err != nil || len(tools) != 1 {
		t.Fatalf("allow-new policy should re-approve: tools=%d err=%v", len(tools), err)
	}
}

// Env-leak: a plugin tool subprocess must not inherit provider keys or
// REFLECT_* control vars from the parent process.
func TestPluginToolEnv_DoesNotLeakSecrets(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		if _, lookErr := filepath.Abs("/bin/sh"); lookErr != nil {
			t.Skip("sh unavailable")
		}
	}
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "sk-plugin-secret")
	t.Setenv("REFLECT_PRIVATE_TOKEN", "reflect-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")

	root := t.TempDir()
	dir := filepath.Join(root, "envkit")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf 'key=%s refl=%s ant=%s path=%s' \"$OPENAI_API_KEY\" \"$REFLECT_PRIVATE_TOKEN\" \"$ANTHROPIC_API_KEY\" \"${PATH:+set}\"\n"
	if err := os.WriteFile(filepath.Join(dir, "showenv.sh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m := ManifestV2{Name: "envkit", Version: "1.0.0", Tools: []ManifestTool{{Name: "show", Command: "./showenv.sh"}}}
	if err := WriteManifestV2(dir, &m); err != nil {
		t.Fatal(err)
	}
	pm := NewPluginManager(root)
	if err := pm.LoadAll(); err != nil {
		t.Fatal(err)
	}
	out, err := pm.Execute(context.Background(), "envkit", "show", nil)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	for _, secret := range []string{"sk-plugin-secret", "reflect-secret", "sk-ant-secret"} {
		if strings.Contains(out, secret) {
			t.Fatalf("secret %q leaked into plugin subprocess env: %s", secret, out)
		}
	}
	if !strings.Contains(out, "path=set") {
		t.Fatalf("allowlisted PATH should reach the plugin subprocess: %s", out)
	}
}
