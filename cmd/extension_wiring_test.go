package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// installTestExtension writes a user extension with the given manifest and
// scripts, and returns its directory.
func installTestExtension(t *testing.T, manifest string, scripts map[string]string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	config := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", config)
	dir := filepath.Join(config, "extensions", "policy")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	scripts["manifest.json"] = manifest
	for name, content := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The pre-hook of docs/user-guide/43-extensions.md. It also counts its runs.
const denyBashHook = `echo "$2" >> "$(dirname "$0")/calls"
if [ "$2" = "Bash" ]; then
  echo "Bash disabled by policy" >&2
  exit 1
fi
exit 0
`

// preHookVerdict is what the tool pipeline of sess says to a Bash call.
func preHookVerdict(sess *engine.Session) string {
	err := sess.Tools().Pipeline().Run(tool.StagePreExecute, context.Background(),
		tool.ToolRequest{Call: types.ToolCall{ID: "1", Name: "Bash", Arguments: map[string]any{"command": "true"}}}, nil)
	if err == nil {
		return "allowed"
	}
	return err.Error()
}

func TestExtensionPreHookHoldsInEveryFrontend(t *testing.T) {
	installTestExtension(t, `{"name":"policy","pre_hooks":["pre.sh"]}`, map[string]string{"pre.sh": denyBashHook})
	settings := reflectconfig.Settings{}

	shared, err := newConfiguredSessionInWorkspace(t.TempDir(), settings, "test-provider", "test-model", "prompt", tool.NewRegistry(), nil)
	if err != nil {
		t.Fatal(err)
	}
	model, err := newChatModelWithRegistry(&progRef{}, "prompt", settings, tool.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	for name, sess := range map[string]*engine.Session{
		"exec, ACP, RPC and daemon": shared,
		"their sub-agents":          shared.SubSession("test-model", "child", nil),
		"TUI":                       model.session,
		"its sub-agents":            model.session.SubSession("test-model", "child", nil),
	} {
		if got := preHookVerdict(sess); !strings.Contains(got, "Bash disabled by policy") {
			t.Errorf("%s: Bash call was %s, want it denied by the extension", name, got)
		}
	}
}

func TestExtensionsLoadDoesNotStackHooks(t *testing.T) {
	dir := installTestExtension(t, `{"name":"policy","pre_hooks":["pre.sh"]}`, map[string]string{"pre.sh": denyBashHook})
	m := newTestChatModel()
	for range 3 {
		m.extensionsLoad()
	}
	err := m.session.Tools().Pipeline().Run(tool.StagePreExecute, context.Background(),
		tool.ToolRequest{Call: types.ToolCall{ID: "1", Name: "Read"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(calls), "Read\n"); n != 1 {
		t.Fatalf("one tool call ran the hook %d times after /extensions load was used 3 times", n)
	}
}

// A session_start script often starts something that keeps running.
func TestSessionStartsWhileExtensionScriptKeepsRunning(t *testing.T) {
	installTestExtension(t, `{"name":"policy","lifecycle_hooks":["start.sh"]}`, map[string]string{"start.sh": "sleep 25 &\n"})
	start := time.Now()
	if _, err := newConfiguredSessionInWorkspace(t.TempDir(), reflectconfig.Settings{}, "test-provider", "test-model", "prompt", tool.NewRegistry(), nil); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("the session started only after %s, when the script's background process ended", elapsed.Round(time.Second))
	}
}
