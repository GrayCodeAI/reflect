package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/plugin"
)

func TestBrowserInventoryMatchesHarnessProfile(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	managed := t.TempDir()
	t.Setenv("REFLECT_MANAGED_PLUGINS", managed)
	t.Chdir(t.TempDir())
	m := plugin.ManifestV2{Name: "team-review", Version: "1.0.0", WebCards: []plugin.WebCard{{Title: "Review", Draft: "Review this change."}}}
	if err := plugin.WriteManifestV2(filepath.Join(managed, m.Name), &m); err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetInstalledEnabled("", m.Name, true); err != nil {
		t.Fatal(err)
	}
	oldName, previous := harnessProfile, mountedHarness.Swap(nil)
	t.Cleanup(func() { harnessProfile = oldName; mountedHarness.Store(previous) })
	for _, name := range []string{"default", "minimal", "offline"} {
		harnessProfile = name
		inventory, err := browserInventory()
		if err != nil {
			t.Fatal(err)
		}
		if inventory.Profile != name || len(inventory.Packages) != 1 || inventory.Packages[0].Name != m.Name {
			t.Fatalf("profile %s inventory missing its package", name)
		}
		var found bool
		for _, binding := range inventory.Bindings {
			if binding.Slot == "extensions.web" {
				found = true
			}
		}
		if found != (name == "default") || found != (len(inventory.Packages[0].Cards) == 1) {
			t.Fatalf("profile %s: slot=%t cards=%v", name, found, inventory.Packages[0].Cards)
		}
	}
}

func TestBrowserScheduleControlsFollowToolBindings(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Chdir(t.TempDir())
	oldPatches, oldName, mounted := harnessPatches, harnessProfile, mountedHarness.Swap(nil)
	t.Cleanup(func() { harnessPatches = oldPatches; harnessProfile = oldName; mountedHarness.Store(mounted) })
	harnessProfile = "default"
	f := filepath.Join(t.TempDir(), "schedule.json")
	harnessPatches = []string{f}
	for _, tc := range []struct {
		patch          string
		create, remove bool
	}{
		{`{"plugins":[]}`, true, true},
		{`{"plugins":[{"id":"tool.ScheduleCreate","enabled":false}]}`, false, true},
		{`{"plugins":[{"id":"tool.ScheduleDelete","enabled":false}]}`, true, false},
		{`{"plugins":[{"id":"tools","plugin":"tools.empty"}]}`, false, false},
	} {
		if err := os.WriteFile(f, []byte(tc.patch), 0o600); err != nil {
			t.Fatal(err)
		}
		got := browserScheduleControls()
		if got.Create != tc.create || got.Remove != tc.remove {
			t.Fatalf("bindings %s: %+v", tc.patch, got)
		}
	}
}
