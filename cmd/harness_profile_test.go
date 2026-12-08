package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/spf13/cobra"
)

func TestHarnessProfileControlsDiscoveryAndDispatch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	const patch = `{"plugins":[{"id":"command.mission","enabled":false},{"id":"slash.theme","enabled":false}]}`
	if err := os.Mkdir(filepath.Join(dir, "harness"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "harness", "patch.json"), []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_PROFILE", "offline")
	previous := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(previous) })
	if err := prepareHarness(rootCmd); err != nil {
		t.Fatal(err)
	}
	cmd, _, err := rootCmd.Find([]string{"mission", "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareHarness(cmd); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled command: %v", err)
	}
	list := slashCommands()
	if slices.Contains(list, "/theme") || slices.Contains(list, "/themes") || !slices.Contains(list, "/help") {
		t.Fatalf("unexpected visible commands: %v", list)
	}
	out := new(bytes.Buffer)
	tree := &cobra.Command{}
	tree.SetOut(out)
	if err := printHarnessPlan(tree); err != nil {
		t.Fatal(err)
	}
	var dump struct {
		Profile string
		Plugins []profile.Row
	}
	if err := json.Unmarshal(out.Bytes(), &dump); err != nil {
		t.Fatal(err)
	}
	if dump.Profile != "offline" || len(dump.Plugins) == 0 {
		t.Fatalf("bad dump: %s", out)
	}
	for _, row := range dump.Plugins {
		if (strings.HasPrefix(row.ID, "tool.") || strings.HasPrefix(row.ID, "tools.")) && row.Enabled {
			t.Fatalf("empty registry advertised tool: %+v", row)
		}
	}
}

func TestProfileCanActivateItsOwnMissingBundle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	t.Chdir(t.TempDir())
	previous := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(previous) })
	if err := os.Mkdir(filepath.Join(dir, "harness"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "harness", "patch.json"), []byte(`{"bundles":["plugin:example"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareHarness(execCmd); err == nil {
		t.Fatal("normal command accepted unavailable bundle")
	}
	if err := prepareHarness(pluginActivateCmd); err != nil {
		t.Fatalf("cannot reactivate package: %v", err)
	}
}

func TestInstalledPresetRebasesPackagedModel(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	t.Chdir(t.TempDir())
	pkg := t.TempDir()
	files := map[string]string{
		"plugin.json":  `{"name":"preset-sample","version":"1.0.0","description":"preset fixture","harness_bundle":"harness.json"}`,
		"harness.json": `{"presets":{"local":{"plugins":[{"id":"model","plugin":"model.command","config":{"executable":"${plugin_root}/local","model":"fixture"}}]}}}`,
		"local":        "#!/bin/sh\nexit 0\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(pkg, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := plugin.Install(pkg); err != nil {
		t.Fatal(err)
	}
	if err := pluginActivateCmd.RunE(pluginActivateCmd, []string{"preset-sample"}); err != nil {
		t.Fatal(err)
	}
	layer, err := installedHarnessBundle("preset-sample")
	if err != nil {
		t.Fatal(err)
	}
	bindings := layer.Presets["local"].Plugins
	if len(bindings) != 1 {
		t.Fatalf("preset bindings %v", bindings)
	}
	model, err := commandModel(bindings[0].Config)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(model.Executable) || filepath.Base(model.Executable) != "local" {
		t.Fatalf("packaged model %q", model.Executable)
	}
}
