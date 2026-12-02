package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestNativeShellRunsThroughWorkspaceBashPolicy(t *testing.T) {
	workspace := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SANDBOX", "")
	patch := filepath.Join(t.TempDir(), "shell.json")
	if err := os.WriteFile(patch, []byte(`{"plugins":[{"id":"shell","plugin":"shell.fixture"},{"id":"tools.mcp","enabled":false},{"id":"tools.installed","enabled":false}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := harnessPatches
	harnessPatches = []string{patch}
	t.Cleanup(func() { harnessPatches = previous })
	calls := 0
	provider := engine.HarnessPlugin{Name: "shell.fixture", Shell: func(ctx context.Context, cwd, command string) (string, error) {
		calls++
		if cwd != workspace || command != "pwd" {
			t.Fatalf("unexpected shell input %q %q", cwd, command)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing shell timeout")
		}
		return "from backend", nil
	}}
	err := withNativeHarness([]engine.HarnessPlugin{provider}, func() error {
		plan, err := resolveHarnessPlan()
		if err != nil {
			return err
		}
		reg, err := registryForWorkspace(plan, reflectconfig.Settings{}, workspace)
		if err != nil {
			return err
		}
		bash, ok := reg.Get("Bash")
		if !ok {
			t.Fatal("Bash missing")
		}
		ctx := tool.WithToolContext(t.Context(), &tool.ToolContext{WorkingDir: workspace})
		got, err := bash.Execute(ctx, []byte(`{"command":"pwd"}`))
		if err != nil || got != "from backend" {
			t.Fatalf("shell result %q %v", got, err)
		}
		ctx = tool.WithToolContext(ctx, &tool.ToolContext{WorkingDir: workspace, ReadOnlyBash: true})
		if _, err := bash.Execute(ctx, []byte(`{"command":"touch unrelated"}`)); err == nil {
			t.Fatal("read-only policy allowed a write")
		}
		if calls != 1 {
			t.Fatalf("backend calls %d", calls)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
