package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func setupApproveTestEnv(t *testing.T) (stateDir, configDir string) {
	t.Helper()
	stateDir, configDir = t.TempDir(), t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	t.Setenv("REFLECT_CONFIG_DIR", configDir)
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	t.Setenv(extensionconsent.EnvMode, "enforce")
	t.Cleanup(func() { extensionsConsentListJSON = false })
	return stateDir, configDir
}

func approveCheck(t *testing.T, id string, caps []string) extensionconsent.Status {
	t.Helper()
	status, _, _, err := extensionconsent.Open("").Check(id, caps)
	if err != nil {
		t.Fatalf("Check(%q): %v", id, err)
	}
	return status
}

// Hook: the file's current frontmatter capabilities are recomputed with
// hooks.FileCapabilities and recorded over the stale approval.
func TestExtensionsConsentApproveHook(t *testing.T) {
	setupApproveTestEnv(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "fmt-go.md")
	content := "---\nname: fmt-go\nevent: post_tool\ncommand: gofmt -w .\npattern: \"*.go\"\n---\nbody\n"
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	caps, ok := hooks.FileCapabilities([]byte(content))
	if !ok {
		t.Fatal("fixture hook has no capabilities")
	}
	id := hooks.ConsentIDForFile(file)
	store := extensionconsent.Open("")
	if err := store.Approve(id, []string{"hook:stale-capability"}); err != nil {
		t.Fatal(err)
	}

	// Headless without --yes fails closed and records nothing.
	before, _, _, _ := store.Check(id, caps)
	if _, err := runExtensionsCmd(t, "extensions", "consent", "approve", id); err == nil {
		t.Fatal("approve without --yes in a non-interactive test must fail closed")
	}
	if after, _, _, _ := store.Check(id, caps); after != before {
		t.Fatalf("unconfirmed approve changed consent state: %s -> %s", before, after)
	}

	out, err := runExtensionsCmd(t, "extensions", "consent", "approve", id, "--yes")
	if err != nil {
		t.Fatalf("consent approve: %v (%s)", err, out)
	}
	if !strings.Contains(out, "changed since approval") || !strings.Contains(out, id) {
		t.Fatalf("approve output must show the change:\n%s", out)
	}
	if got := approveCheck(t, id, caps); got != extensionconsent.StatusApproved {
		t.Fatalf("Check after approve = %s, want approved", got)
	}

	// Re-approving an already-current hash is a no-op success, no prompt.
	out, err = runExtensionsCmd(t, "extensions", "consent", "approve", id)
	if err != nil {
		t.Fatalf("re-approve of current hash: %v (%s)", err, out)
	}
	if !strings.Contains(out, "Already approved") {
		t.Fatalf("re-approve output:\n%s", out)
	}
}

// Settings MCP: capabilities recomputed via mcpServerCapabilities over the
// global settings server of the same name.
func TestExtensionsConsentApproveMCP(t *testing.T) {
	_, configDir := setupApproveTestEnv(t)
	settings := []byte(`{"mcp_servers":[{"name":"demo","command":"run-server","args":["--x"],"env":{"TOKEN":"s3cret"}}]}`)
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), settings, 0o644); err != nil {
		t.Fatal(err)
	}
	// Guard the fixture location matches what the loader reads.
	if got := storage.SettingsPath(); got != filepath.Join(configDir, "settings.json") {
		t.Fatalf("SettingsPath = %q, want fixture path", got)
	}
	cfg := reflectconfig.MCPServerConfig{Name: "demo", Command: "run-server", Args: []string{"--x"}, Env: map[string]string{"TOKEN": "s3cret"}}
	caps := mcpServerCapabilities(cfg)
	id := "mcp:demo"
	if err := extensionconsent.Open("").Approve(id, []string{"mcp:stale"}); err != nil {
		t.Fatal(err)
	}

	out, err := runExtensionsCmd(t, "extensions", "consent", "approve", id, "--yes")
	if err != nil {
		t.Fatalf("consent approve mcp: %v (%s)", err, out)
	}
	if !strings.Contains(out, "settings MCP server demo") {
		t.Fatalf("approve output missing source:\n%s", out)
	}
	if got := approveCheck(t, id, caps); got != extensionconsent.StatusApproved {
		t.Fatalf("Check after approve = %s, want approved (caps %v)", got, caps)
	}

	// Unknown server name is an error, not a silent approval.
	unknownID := "mcp:missing"
	if _, err := runExtensionsCmd(t, "extensions", "consent", "approve", unknownID, "--yes"); err == nil {
		t.Fatal("approve of unknown MCP server should fail")
	}
	if _, ok := mustListConsents(t)[unknownID]; ok {
		t.Fatal("failed approve recorded a consent")
	}
}

// Plugin: located under the user scope dir by consent ID; capabilities from
// plugin.ConsentCapsForPackageDir (parity-pinned in internal/plugin).
func TestExtensionsConsentApprovePlugin(t *testing.T) {
	stateDir, _ := setupApproveTestEnv(t)
	dir := filepath.Join(stateDir, "plugins", "demoplug")
	m := plugin.ManifestV2{Name: "demoplug", Version: "1.0.0", Tools: []plugin.ManifestTool{{Name: "call", Command: "cat"}}}
	if err := plugin.WriteManifestV2(dir, &m); err != nil {
		t.Fatal(err)
	}
	id, caps := plugin.ConsentCapsForPackageDir(dir)
	if err := extensionconsent.Open("").Approve(id, []string{"tool:call=stale"}); err != nil {
		t.Fatal(err)
	}

	out, err := runExtensionsCmd(t, "extensions", "consent", "approve", id, "--yes")
	if err != nil {
		t.Fatalf("consent approve plugin: %v (%s)", err, out)
	}
	if !strings.Contains(out, "plugin package") {
		t.Fatalf("approve output missing source:\n%s", out)
	}
	if got := approveCheck(t, id, caps); got != extensionconsent.StatusApproved {
		t.Fatalf("Check after approve = %s, want approved", got)
	}
}

// Unknown plugin IDs and unsupported ID kinds fail without recording.
func TestExtensionsConsentApproveNotFound(t *testing.T) {
	setupApproveTestEnv(t)
	for _, id := range []string{"plugin:ghost@000000000000", "bogus:thing", "hook:/nonexistent/hook.md"} {
		if _, err := runExtensionsCmd(t, "extensions", "consent", "approve", id, "--yes"); err == nil {
			t.Fatalf("approve of %q should fail", id)
		}
		if _, ok := mustListConsents(t)[id]; ok {
			t.Fatalf("approve of %q recorded a consent despite failing", id)
		}
	}
}

func mustListConsents(t *testing.T) map[string]extensionconsent.Record {
	t.Helper()
	records, err := extensionconsent.Open("").List()
	if err != nil {
		t.Fatal(err)
	}
	return records
}
