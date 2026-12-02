package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestInstalledToolEntersAgentRegistryAfterActivation(t *testing.T) {
	off := false
	plan := toolPlanForTest(t, profile.Binding{ID: "tools.mcp", Enabled: &off})
	project := t.TempDir()
	t.Chdir(project)
	src := t.TempDir()
	manifest := plugin.ManifestV2{
		Name: "example", Version: "1.0.0",
		Tools: []plugin.ManifestTool{{
			Name: "echo", Description: "Echo the supplied input", Command: "./echo.sh",
			Args: []string{"two words"}, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string"}}},
		}},
	}
	if err := plugin.WriteManifestV2(src, &manifest); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s|%s|%s|' \"$#\" \"$1\" \"$REFLECT_PLUGIN_NAME\"\ncat\n"
	if err := os.WriteFile(filepath.Join(src, "echo.sh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := pluginInstallDynamicCmd.RunE(pluginInstallDynamicCmd, []string{src}); err != nil {
		t.Fatal(err)
	}
	lookup := func() (tool.Tool, bool) {
		t.Helper()
		reg, err := registryForPlan(plan, reflectconfig.Settings{})
		if err != nil {
			t.Fatal(err)
		}
		return reg.Get("plugin__example__echo")
	}
	if _, ok := lookup(); ok {
		t.Fatal("new installation exposed a tool before activation")
	}
	if err := pluginActivateCmd.RunE(pluginActivateCmd, []string{"example"}); err != nil {
		t.Fatal(err)
	}
	stored, err := plugin.InstalledStatus(project)
	if err != nil || len(stored) != 1 || stored[0].State != plugin.StateActive {
		t.Fatalf("persisted status = %+v, %v", stored, err)
	}
	external, ok := lookup()
	if !ok {
		t.Fatal("activated tool missing from a fresh agent registry")
	}
	if u, ok := external.(tool.UntrustedTool); !ok || !u.Untrusted() {
		t.Fatal("installed tool lost its external permission classification")
	}
	input := json.RawMessage(`{"message":"hello"}`)
	out, err := external.Execute(t.Context(), input)
	if err != nil || out != "1|two words|example|"+string(input) {
		t.Fatalf("tool result = %q, %v", out, err)
	}
	if err := pluginDeactivateCmd.RunE(pluginDeactivateCmd, []string{"example"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := lookup(); ok {
		t.Fatal("deactivated tool survived fresh registry composition")
	}
	if err := pluginActivateCmd.RunE(pluginActivateCmd, []string{"example"}); err != nil {
		t.Fatal(err)
	}
	if err := plugin.Uninstall("example"); err != nil {
		t.Fatal(err)
	}
	if err := plugin.Install(src); err != nil {
		t.Fatal(err)
	}
	if _, ok := lookup(); ok {
		t.Fatal("reinstalled plugin inherited approval after uninstall")
	}
}
