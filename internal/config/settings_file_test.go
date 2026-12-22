package config

import (
	"os"
	"path/filepath"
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
