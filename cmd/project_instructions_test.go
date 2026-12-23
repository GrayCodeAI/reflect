package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// The instructions of a project used to reach the model only in the terminal
// UI: not in `reflect exec`, over ACP, in the daemon or in missions.
func TestEveryHostGivesTheModelTheProjectInstructions(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	t.Setenv("HOME", t.TempDir())
	const rule = "Always run make check-everything."
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(rule+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// ACP and daemon sessions can be in another folder than the process.
	t.Chdir(t.TempDir())
	prompt, err := buildSystemPromptWithOptions(dir, true, true)
	if err != nil || strings.Count(prompt, rule) != 1 {
		t.Errorf("a session in a folder has the instructions %d times, want once (%v)", strings.Count(prompt, rule), err)
	}

	t.Chdir(dir)
	prompt, err = buildSystemPrompt()
	if err != nil || strings.Count(prompt, rule) != 1 {
		t.Errorf("a run has the instructions %d times, want once (%v)", strings.Count(prompt, rule), err)
	}
	// The terminal UI starts without them and adds them when it is on screen.
	startup, err := buildStartupSystemPrompt()
	if err != nil || strings.Contains(startup, rule) {
		t.Errorf("the prompt at startup has the instructions already (%v)", err)
	}
	if got := buildDeferredWorkspacePromptContext(); strings.Count(got, rule) != 1 {
		t.Errorf("the context added later has the instructions %d times, want once", strings.Count(got, rule))
	}
}
