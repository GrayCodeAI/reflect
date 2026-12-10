package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func toolPlanForTest(t *testing.T, bindings ...profile.Binding) profile.Plan {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	plan, err := profile.Resolve(toolPluginSlots(), toolPluginAlternatives(), []profile.Layer{{Plugins: bindings}})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestHarnessToolPlanControlsRegistrationAndAliases(t *testing.T) {
	off := false
	plan := toolPlanForTest(
		t,
		profile.Binding{ID: "tool.Read", Enabled: &off},
		profile.Binding{ID: "tool.LSP", Enabled: &off},
		profile.Binding{ID: "tool.Git", Enabled: &off},
		profile.Binding{ID: "tools.mcp", Enabled: &off},
	)
	// A host manifest cannot take over a disabled tool's canonical or legacy name.
	hostDir := filepath.Join(os.Getenv("REFLECT_CONFIG_DIR"), "host_tools")
	if err := os.MkdirAll(hostDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostDir, "read.json"), []byte(`{"name":"file_read","command":"unused"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := registryForPlan(plan, reflectconfig.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	reg.PromoteForIntent("git commit")
	for _, name := range []string{"Read", "file_read", "LSP", "Git", "git"} {
		if _, ok := reg.Get(name); ok || reg.IsModelVisible(name) {
			t.Fatalf("disabled name %s registered", name)
		}
	}
	if !reg.IsModelVisible("Write") || !reg.IsModelVisible("GitHistory") {
		t.Fatal("expected an eager tool and a promoted git tool")
	}
	eager, lazy := selectedNativeTools(plan)
	if findToolBySpec(append(eager, lazy...), "file_read") != nil {
		t.Fatal("disabled alias appeared in tool inventory")
	}
}

func TestHarnessEmptyToolsSkipsNativeAndExternalContributors(t *testing.T) {
	plan := toolPlanForTest(t, profile.Binding{ID: "tools", Plugin: "tools.empty"})
	reg, err := registryForPlan(plan, reflectconfig.Settings{MCPServers: []reflectconfig.MCPServerConfig{{Name: "unused", Command: "unused"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.PrimaryTools()) != 0 || len(reg.RelayTools()) != 0 {
		t.Fatal("empty provider registered tools")
	}
}

func TestHarnessToolSelectionAppliesToLazyAndMCPPlugins(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	plan := toolPlanForTest(t)
	beforeLoader, beforeSet, beforeSpecs := defaultRegistryLoadMCPTools, toolsFlagSet, toolsFlag
	t.Cleanup(func() {
		defaultRegistryLoadMCPTools, toolsFlagSet, toolsFlag = beforeLoader, beforeSet, beforeSpecs
	})
	defaultRegistryLoadMCPTools = func(context.Context, string, string, tool.MCPToolOptions, ...string) ([]tool.Tool, error) {
		return []tool.Tool{registryTestTool{"mcp__demo__resource"}, registryTestTool{"mcp__demo__other"}}, nil
	}
	toolsFlagSet, toolsFlag = true, []string{"Git,mcp__demo__resource"}
	reg, err := registryForPlan(plan, reflectconfig.Settings{MCPServers: []reflectconfig.MCPServerConfig{{Name: "demo", Command: "example"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.PrimaryTools()) != 2 || !reg.IsModelVisible("Git") || !reg.IsModelVisible("mcp__demo__resource") {
		t.Fatalf("unexpected selected tool set: %v", reg.ModelVisibleNames())
	}
}
