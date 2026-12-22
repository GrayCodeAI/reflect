package tool

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
	"github.com/GrayCodeAI/reflect/internal/terminal"
)

// Commands must not leave the sandbox because the settings file has a typo or is
// only half written at that moment.
func TestBrokenSettingsFileDoesNotTurnOffTheSandbox(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	t.Setenv("REFLECT_SANDBOX", "")
	t.Setenv("REFLECT_SANDBOX_PRESET", "")
	t.Chdir(t.TempDir())
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"sandbox": "docker",`), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := resolveBashSandboxConfig(sandbox.Config{}); err == nil {
		t.Errorf("Bash would run with sandbox mode %q", cfg.Mode)
	}
	if _, _, err := terminalAccess(t.Context(), terminal.DefaultStore(), "s1"); err == nil {
		t.Error("a terminal would open outside the sandbox")
	}
}
