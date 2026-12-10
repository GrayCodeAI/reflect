package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextSubcommand_ShowsInstructionInspector(t *testing.T) {
	// Isolate the user instruction file so a developer machine's
	// ~/.reflect/ZERO.md cannot leak in.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	agentsPath := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte("context instructions"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	_ = os.Chdir(dir)
	defer os.Chdir(orig)

	for _, text := range []string{"/context", "/context show"} {
		m := &chatModel{}
		_, _ = (&contextSubcommand{}).Handle(m, nil, text)
		if len(m.messages) == 0 {
			t.Fatalf("%s produced no messages", text)
		}
		content := m.messages[len(m.messages)-1].content
		if !strings.Contains(content, "Loaded instruction files (1):") {
			t.Errorf("%s missing instruction inspector:\n%s", text, content)
		}
		if !strings.Contains(content, agentsPath) {
			t.Errorf("%s inspector missing loaded path %s:\n%s", text, agentsPath, content)
		}
	}
}
