package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Reflect's own bookkeeping belongs in its state directory. In the project it
// makes a clean checkout dirty and ends up in commits, with the user's prompts.
func TestRunLeavesTheProjectTreeClean(t *testing.T) {
	provider := scriptedProvider(t)
	home, project := t.TempDir(), t.TempDir()
	runGitTestCmd(t, project, "init", "-b", "main")
	config := filepath.Join(home, "config")
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{"custom_providers":[{"name":"fake","base_url":"%s/v1","model":"fake-model","tools":true}]}`, provider)
	if err := os.WriteFile(filepath.Join(config, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"trust", "add", project}, {"exec", "say done"}} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
		cmd.Dir = project
		// Nothing is inherited: no real keys, no real settings.
		cmd.Env = []string{
			childEnv + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home,
			"REFLECT_CONFIG_DIR=" + config, "REFLECT_STATE_DIR=" + filepath.Join(home, "state"), "REFLECT_CACHE_DIR=" + filepath.Join(home, "cache"),
			"RELAY_STATE_DIR=" + filepath.Join(home, "state"), "REFLECT_AUTO_REFRESH_CATALOG=0", "DBUS_SESSION_BUS_ADDRESS=disabled:",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if status := runGitTestCmd(t, project, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("the run left files in the project:\n%s", status)
	}
}
