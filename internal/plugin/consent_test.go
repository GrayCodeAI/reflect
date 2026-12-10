package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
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

// Parity pin for `extensions consent approve`: the exported
// ConsentCapsForPackageDir must compute the same ID + capabilities the
// loader gate (gatePackageConsent) uses, so an approval recorded through
// the CLI satisfies the gate — and a manifest change is detected as
// StatusChanged through the same path.
func TestConsentCapsForPackageDirMatchesGate(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv(extensionconsent.EnvMode, "enforce")

	dir := filepath.Join(t.TempDir(), "paritykit")
	write := func(command string) {
		t.Helper()
		m := ManifestV2{Name: "paritykit", Version: "1.0.0", Tools: []ManifestTool{{Name: "call", Command: command}}}
		if err := WriteManifestV2(dir, &m); err != nil {
			t.Fatal(err)
		}
	}
	write("cat")

	id1, caps1 := ConsentCapsForPackageDir(dir)
	// The exported wrapper is exactly the loader's internal computation.
	if id2, caps2 := consentCapsForPackage(dir, nil); id1 != id2 || strings.Join(caps1, "\n") != strings.Join(caps2, "\n") {
		t.Fatalf("ConsentCapsForPackageDir = (%q, %v), loader computes (%q, %v)", id1, caps1, id2, caps2)
	}
	store := extensionconsent.Open("")
	if err := store.Approve(id1, caps1); err != nil {
		t.Fatal(err)
	}
	if err := gatePackageConsent(context.Background(), dir, nil, true); err != nil {
		t.Fatalf("gate after approve via wrapper caps: %v", err)
	}

	write("dog")
	idChanged, capsChanged := ConsentCapsForPackageDir(dir)
	if idChanged != id1 {
		t.Fatalf("consent ID changed with manifest edit: %q vs %q", idChanged, id1)
	}
	status, _, _, err := store.Check(id1, capsChanged)
	if err != nil || status != extensionconsent.StatusChanged {
		t.Fatalf("Check after manifest edit = %s (%v), want changed", status, err)
	}
	if err := gatePackageConsent(context.Background(), dir, nil, true); err == nil {
		t.Fatal("gate must withhold the changed package until re-approved")
	}
	if err := store.Approve(idChanged, capsChanged); err != nil {
		t.Fatal(err)
	}
	if err := gatePackageConsent(context.Background(), dir, nil, true); err != nil {
		t.Fatalf("gate after re-approve via wrapper caps: %v", err)
	}
}
