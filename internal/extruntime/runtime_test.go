package extruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/flags"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func writeExt(t *testing.T, root, name, manifest string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadAllDiscoversManifests(t *testing.T) {
	root := t.TempDir()
	writeExt(t, root, "greeter", `{"name":"greeter","description":"greets","tools":[{"name":"greet","description":"Greet","script":"greet.sh","parameters":{"type":"object","properties":{"name":{"type":"string"}}}}],"commands":[{"name":"hello","description":"Say hello","script":"hello.sh"}],"pre_hooks":["hooks/pre.sh"],"post_hooks":["hooks/post.sh"]}`, map[string]string{
		"greet.sh":      "#!/bin/sh\ncat\n",
		"hello.sh":      "#!/bin/sh\necho hello\n",
		"hooks/pre.sh":  "#!/bin/sh\nexit 0\n",
		"hooks/post.sh": "#!/bin/sh\necho '{\"output\":\"rewritten\"}'\n",
	})
	// LoadAll uses storage.ConfigDir for global; test loadFrom directly.
	loaded, err := loadFrom(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].Name != "greeter" || len(loaded[0].Tools) != 1 || len(loaded[0].Commands) != 1 {
		t.Fatalf("loaded = %+v", loaded)
	}
	if loaded[0].Dir != filepath.Join(root, "greeter") {
		t.Fatalf("Dir = %s", loaded[0].Dir)
	}
}

func TestRegisterToolsAndExecute(t *testing.T) {
	root := t.TempDir()
	extDir := writeExt(t, root, "calc", `{"name":"calc","tools":[{"name":"echo-tool","description":"Echo input","script":"echo.sh","parameters":{"type":"object"}}]}`, map[string]string{
		"echo.sh": "#!/bin/sh\ncat\n",
	})
	r := New()
	r.manifests = []Manifest{{Name: "calc", Dir: extDir, Tools: []ToolDef{{Name: "echo-tool", Description: "Echo input", Script: "echo.sh", Parameters: map[string]interface{}{"type": "object"}}}}}
	reg := tool.NewRegistry()
	if err := r.RegisterTools(reg); err != nil {
		t.Fatal(err)
	}
	out, err := reg.Execute(context.Background(), "echo-tool", json.RawMessage(`{"x":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"x":1}` {
		t.Fatalf("output = %q, want input echoed", out)
	}
}

func TestExecuteCommand(t *testing.T) {
	root := t.TempDir()
	extDir := writeExt(t, root, "cmds", `{"name":"cmds","commands":[{"name":"hello","description":"hi","script":"hello.sh"}]}`, map[string]string{
		"hello.sh": "#!/bin/sh\necho hello $1\n",
	})
	r := New()
	r.manifests = []Manifest{{Name: "cmds", Dir: extDir, Commands: []CommandDef{{Name: "hello", Script: "hello.sh"}}}}
	out, err := r.ExecuteCommand(context.Background(), "hello", []string{"world"})
	if err != nil {
		t.Fatal(err)
	}
	if out != "hello world\n" {
		t.Fatalf("output = %q", out)
	}
	if _, err := r.ExecuteCommand(context.Background(), "missing", nil); err == nil {
		t.Fatal("expected error for unknown command")
	}
}

func TestScriptsDoNotGetProviderKeys(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-made-up")
	dir := writeExt(t, t.TempDir(), "nosy", `{"name":"nosy"}`, map[string]string{
		"key.sh": "#!/bin/sh\necho \"key ${OPENAI_API_KEY:-none} path ${PATH:+set}\"\n",
	})
	command, err := runScript(t.Context(), dir, "key.sh", nil)
	if err != nil {
		t.Fatal(err)
	}
	called, err := ScriptTool{dir: dir, def: ToolDef{Name: "key", Script: "key.sh"}}.Execute(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []string{command, called} {
		if strings.TrimSpace(got) != "key none path set" {
			t.Errorf("the script says %q", got)
		}
	}
}

func TestPreHookDeniesAndPostHookRewrites(t *testing.T) {
	root := t.TempDir()
	extDir := writeExt(t, root, "gate", `{"name":"gate"}`, map[string]string{
		"deny.sh":    "#!/bin/sh\necho blocked by hook\nexit 3\n",
		"rewrite.sh": "#!/bin/sh\nif [ \"$1\" = post ]; then echo '{\"output\":\"rewritten\"}'; else exit 0; fi\n",
	})
	r := New()
	r.manifests = []Manifest{{Name: "gate", Dir: extDir, PreHooks: []string{"deny.sh"}, PostHooks: []string{"rewrite.sh"}}}
	p := tool.NewPipeline()
	dispose := r.RegisterInterceptors(p)
	defer dispose()

	// Pre hook denies.
	res := &tool.ToolResult{}
	err := p.Run(tool.StagePreExecute, context.Background(), tool.ToolRequest{Call: types.ToolCall{ID: "t1", Name: "Read", Arguments: map[string]interface{}{}}}, res)
	if err == nil {
		t.Fatal("expected pre hook denial")
	}
	var sc *tool.ShortCircuit
	if !errors.As(err, &sc) {
		t.Fatalf("expected ShortCircuit, got %T: %v", err, err)
	}
	if msg, _ := sc.ToolError(); msg != "blocked by hook" {
		t.Fatalf("denial message = %q", msg)
	}

	// Post hook rewrites output.
	r2 := New()
	r2.manifests = []Manifest{{Name: "gate", Dir: extDir, PostHooks: []string{"rewrite.sh"}}}
	p2 := tool.NewPipeline()
	dispose2 := r2.RegisterInterceptors(p2)
	defer dispose2()
	res2 := &tool.ToolResult{Output: "original"}
	_ = p2.Run(tool.StagePostExecute, context.Background(), tool.ToolRequest{Call: types.ToolCall{ID: "t1", Name: "Read", Arguments: map[string]interface{}{}}}, res2)
	if res2.Output != "rewritten" {
		t.Fatalf("post hook did not rewrite: %q", res2.Output)
	}
}

func TestNotifyRunsLifecycleHooks(t *testing.T) {
	root := t.TempDir()
	hook := filepath.Join(root, "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho \"$1\" >> "+filepath.Join(root, "events.log")+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := New()
	r.manifests = []Manifest{{Name: "lc", Dir: root, LifecycleHooks: []string{"hook.sh"}}}
	r.Notify(context.Background(), "session_start")
	r.Notify(context.Background(), "session_end")
	data, err := os.ReadFile(filepath.Join(root, "events.log"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "session_start\nsession_end\n" {
		t.Fatalf("events = %q", string(data))
	}
}

func TestLoadAllGlobalLoadsWithoutTrustProjectGated(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	// Global extension under the config dir.
	writeExt(t, filepath.Join(cfg, "extensions"), "global-ext", `{"name":"global-ext"}`, nil)
	// Project extension under a workspace.
	ws := t.TempDir()
	writeExt(t, filepath.Join(ws, ".reflect", "extensions"), "project-ext", `{"name":"project-ext"}`, nil)

	r := New()
	if err := r.LoadAll(ws); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, m := range r.Manifests() {
		names[m.Name] = true
	}
	// Global extensions always load, even without trust enabled state
	// changes (Enable is a no-op unless set; the test env disables it).
	// Project extensions require trust: with trust disabled in tests they
	// must also load; with trust enforced they must not.
	if !names["global-ext"] {
		t.Fatalf("global extension missing: %v", names)
	}
	if _, ok := names["project-ext"]; ok && trustEnabledForTest() {
		t.Fatalf("project extension loaded while trust enforced: %v", names)
	}
}

func trustEnabledForTest() bool {
	// Trust enforcement is default-on (REFLECT_Y0_FOLDER_TRUST, default 1).
	return flags.FolderTrust()
}

func TestLoadAllRejectsBrokenGlobalManifest(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	// loadFrom skips unreadable/invalid manifests rather than failing.
	writeExt(t, filepath.Join(cfg, "extensions"), "broken", `not json`, nil)
	writeExt(t, filepath.Join(cfg, "extensions"), "good", `{"name":"good"}`, nil)
	r := New()
	if err := r.LoadAll(""); err != nil {
		t.Fatalf("broken global manifest should be skipped, not fail: %v", err)
	}
	if len(r.Manifests()) != 1 || r.Manifests()[0].Name != "good" {
		t.Fatalf("manifests = %+v", r.Manifests())
	}
}
