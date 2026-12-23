package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSettingsFile(t *testing.T, content string) (path string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	t.Chdir(t.TempDir())
	path = filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The file still holds the user's rules, although a typo makes it unreadable.
func TestChangingASettingKeepsAFileWithATypo(t *testing.T) {
	for name, content := range map[string]string{
		"syntax": `{"never_allow": ["Bash(rm *)"], "sandbox": "docker",}`,
		"type":   `{"disallowed_tools": ["Bash(rm *)"], "sandbox": "docker", "scroll_speed": "fast"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := writeSettingsFile(t, content)
			if err := SetGlobalSetting("theme", "dark"); err == nil {
				t.Error("the change is reported as saved")
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != content {
				t.Fatalf("the user's settings were replaced by:\n%s", got)
			}
		})
	}
}

// Keys this version does not know belong to the user or to a newer version.
func TestChangingASettingKeepsUnknownKeys(t *testing.T) {
	path := writeSettingsFile(t, `{"$schema": "settings.schema.json", "Theme": "light", "model": "old", "mcpServers": [{"name": "a"}], "from_a_newer_version": {"on": true}}`)
	if err := SetGlobalSetting("theme", "dark"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("%v in:\n%s", err, data)
	}
	if string(got["$schema"]) != `"settings.schema.json"` || got["from_a_newer_version"] == nil {
		t.Errorf("unknown keys were dropped:\n%s", data)
	}
	if string(got["theme"]) != `"dark"` || got["Theme"] != nil || got["model"] != nil || got["mcpServers"] != nil || got["mcp_servers"] == nil {
		t.Errorf("known keys were not rewritten:\n%s", data)
	}
	if len(LoadGlobalSettings().MCPServers) != 1 {
		t.Errorf("servers were lost:\n%s", data)
	}
}

// "autonomy": 0 is Manual. Without the key the default, Semi-auto, applies.
func TestAutonomyZeroInTheFileMeansManual(t *testing.T) {
	for content, explicit := range map[string]bool{`{"autonomy": 0}`: true, `{"theme": "dark"}`: false} {
		writeSettingsFile(t, content)
		if s := LoadSettings(); s.Autonomy != 0 || s.AutonomyExplicit != explicit {
			t.Errorf("%s: autonomy = %d, explicit = %v, want 0, %v", content, s.Autonomy, s.AutonomyExplicit, explicit)
		}
	}
}

// --settings must reach the code that loads the settings again, such as the
// shell tools, and must never be saved.
func TestRunOverrideIsAppliedButNotSaved(t *testing.T) {
	path := writeSettingsFile(t, `{"never_allow": ["Bash(rm:*)"], "autonomy_overrides": {"auto_commit": true}}`)
	const override = `{"sandbox": "docker", "never_allow": ["Bash(touch *)"], "autonomy_overrides": {"auto_network": false}, "frugal": true}`
	session, err := LoadSettingsWithOverride(override)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetRunOverride("") })
	if err := SetRunOverride(override); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]Settings{"session": session, "tools": LoadSettings()} {
		if s.Sandbox != "docker" || len(s.NeverAllow) != 2 || len(s.AutonomyOverrides) != 2 || !s.Frugal {
			t.Errorf("%s: sandbox %q, never %v, overrides %v, frugal %v", name, s.Sandbox, s.NeverAllow, s.AutonomyOverrides, s.Frugal)
		}
	}
	if err := SetGlobalSetting("theme", "dark"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "docker") || strings.Contains(string(data), "touch") {
		t.Errorf("the settings of one run were saved:\n%s", data)
	}
}
