package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

func TestInstalledToolsHonorScopeTrustAndShadowing(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	project := t.TempDir()
	managed := t.TempDir()
	write := func(root, name string) {
		t.Helper()
		m := ManifestV2{Name: name, Version: "1.0.0", Tools: []ManifestTool{{Name: "call", Command: "cat"}}}
		if err := WriteManifestV2(filepath.Join(root, name), &m); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(project, ".reflect", "plugins"), "local")
	write(pluginsDir(), "shared")
	write(managed, "shared")
	if err := SetInstalledEnabled(project, "local", true); err == nil {
		t.Fatal("activated an untrusted project plugin")
	}
	if err := SetInstalledEnabled(project, "shared", true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_MANAGED_PLUGINS", managed)
	assertTools := func(count int) {
		t.Helper()
		tools, err := InstalledTools(project)
		if err != nil || len(tools) != count {
			t.Fatalf("tool count = %d, want %d, err = %v", len(tools), count, err)
		}
	}
	assertTools(0)
	if err := SetInstalledEnabled(project, "shared", false); err != nil {
		t.Fatal(err)
	}
	assertTools(0)
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	assertTools(1)
	store, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(project, "test"); err != nil {
		t.Fatal(err)
	}
	if err := SetInstalledEnabled(project, "local", true); err != nil {
		t.Fatal(err)
	}
	assertTools(2)
	if err := store.Untrust(project); err != nil {
		t.Fatal(err)
	}
	assertTools(1)
}

// Every new session asks for the tools, so an error here would stop them all.
func TestABrokenPluginLosesOnlyItsOwnTools(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	project := t.TempDir()
	write := func(m ManifestV2) {
		t.Helper()
		m.Version = "1.0.0"
		if err := WriteManifestV2(filepath.Join(pluginsDir(), m.Name), &m); err != nil {
			t.Fatal(err)
		}
	}
	names := func() []string {
		t.Helper()
		tools, err := InstalledTools(project)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range tools {
			names = append(names, tool.plugin.Name)
		}
		slices.Sort(names)
		return names
	}
	call := []ManifestTool{{Name: "call", Command: "cat"}}
	write(ManifestV2{Name: "base", Tools: call})
	write(ManifestV2{Name: "user", Tools: call, Dependencies: []string{"base"}})
	write(ManifestV2{Name: "alone", Tools: call})
	for _, name := range []string{"base", "user", "alone"} {
		if err := SetInstalledEnabled(project, name, true); err != nil {
			t.Fatal(err)
		}
	}
	if got := names(); !slices.Equal(got, []string{"alone", "base", "user"}) {
		t.Fatalf("all plugins on: tools of %q", got)
	}
	if err := SetInstalledEnabled(project, "base", false); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"alone"}) {
		t.Errorf("base off: tools of %q", got)
	}
	if err := SetInstalledEnabled(project, "base", true); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"alone", "base", "user"}) {
		t.Errorf("base on again: tools of %q", got)
	}
}

func TestInstalledDaemonOnlyRunsWhenToolIsCalled(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	dir := filepath.Join(pluginsDir(), "rpc")
	project := t.TempDir()
	m := ManifestV2{Name: "rpc", Version: "1.0.0", Mode: "daemon", Entrypoint: "daemon.sh", Tools: []ManifestTool{{Name: "check"}}}
	if err := WriteManifestV2(dir, &m); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nIFS= read -r line\nprintf '%s' \"$line\" > request\nprintf '%s\\n' '{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":\"yes\"}'\n"
	if err := os.WriteFile(filepath.Join(dir, "daemon.sh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SetInstalledEnabled(project, "rpc", true); err != nil {
		t.Fatal(err)
	}
	tools, err := InstalledTools(project)
	if err != nil || len(tools) != 1 {
		t.Fatalf("loaded tools = %+v, %v", tools, err)
	}
	path := filepath.Join(dir, "request")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("registration ran the daemon", err)
	}
	out, err := tools[0].Execute(t.Context(), json.RawMessage(`{"value":7}`))
	if err != nil || out != "yes" {
		t.Fatalf("daemon response = %q, %v", out, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var req struct {
		Method string
		Params struct {
			Name  string
			Input map[string]int
		}
	}
	if err := json.Unmarshal(data, &req); err != nil || req.Method != "tool/call" || req.Params.Name != "check" || req.Params.Input["value"] != 7 {
		t.Fatalf("unexpected daemon request %s, %v", data, err)
	}
}

func TestInstalledPluginHooksAndCommandsAreSessionScoped(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	project := t.TempDir()
	dir := filepath.Join(pluginsDir(), "observer")
	for name, data := range map[string]string{
		"plugin.json":          `{"name":"observer","version":"1.0.0","commands":[{"name":"greet","script":"printf '%s' \"$1\""}],"hooks":[{"event":"session_start","command":"touch manifest-ran"}],"components":{"mcp":[{"name":"docs","command":"docs-mcp"}]}}`,
		"hooks/started.md":     "---\nname: started\nevent: session_start\ncommand: touch file-ran\nasync: true\n---\n",
		"skills/demo/SKILL.md": "---\nname: demo\ndescription: sample\n---\nskill\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := NewRuntime()
	if err := r.LoadForProject(project); err != nil {
		t.Fatal(err)
	}
	if len(r.LifecycleHooks()) != 1 || !r.IsCommand("greet") || len(r.SmartSkills) != 1 || r.SmartSkills[0].Name != "demo" {
		t.Fatal("existing user commands, hooks, or packaged skills missing")
	}
	if err := SetInstalledEnabled(project, "observer", true); err != nil {
		t.Fatal(err)
	}
	if err := r.LoadForProject(project); err != nil {
		t.Fatal(err)
	}
	if got, err := r.ExecuteCommand("greet", []string{"hello world"}); got != "hello world" || err != nil {
		t.Fatalf("slash command returned %q, %v", got, err)
	}
	scoped := hooks.NewRegistry()
	ctx := hooks.WithRegistry(t.Context(), scoped)
	owned := r.LifecycleHooks()
	if len(owned) != 2 {
		t.Fatalf("got %d lifecycle hooks", len(owned))
	}
	for _, h := range owned {
		scoped.Register(h)
	}
	if err := hooks.Execute(ctx, hooks.EventSessionStart, nil); err != nil {
		t.Fatal(err)
	}
	if err := hooks.WaitAsync(ctx); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"file-ran", "manifest-ran"} {
		if _, err := os.Stat(filepath.Join(dir, marker)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.LoadComponents(project, RuntimeComponents{Hooks: true}); err != nil {
		t.Fatal(err)
	}
	if r.IsCommand("greet") || len(r.LifecycleHooks()) != 2 || len(r.SmartSkills) != 0 {
		t.Fatal("hooks-only runtime mounted another contribution")
	}
	if err := r.LoadComponents(project, RuntimeComponents{Commands: true}); err != nil {
		t.Fatal(err)
	}
	if !r.IsCommand("greet") || len(r.LifecycleHooks()) != 0 {
		t.Fatal("commands-only runtime mounted the wrong contributions")
	}
	if err := SetInstalledEnabled(project, "observer", false); err != nil {
		t.Fatal(err)
	}
	if err := r.LoadForProject(project); err != nil {
		t.Fatal(err)
	}
	if len(r.LifecycleHooks()) != 0 || len(r.SmartSkills) != 0 || r.IsCommand("greet") || len(InstalledMCPServers(project)) != 0 {
		t.Fatal("disabled package still contributed commands, MCP, or hooks")
	}
	if _, err := NewSkillRegistry().Get(t.Context(), project, "demo"); err == nil {
		t.Fatal("disabled skill still visible")
	}
}

func TestInstalledProfileBundleRequiresAnActiveScopedPackage(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
	project := t.TempDir()
	dir := filepath.Join(project, ".reflect", "plugins", "bundle")
	m := ManifestV2{Name: "bundle", Version: "1.0.0", HarnessBundle: "profile.json"}
	write := func() {
		t.Helper()
		if err := WriteManifestV2(dir, &m); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if _, _, err := InstalledProfileBundle(project, "bundle"); err == nil {
		t.Fatal("untrusted project bundle was available")
	}
	store, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(project, "test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstalledProfileBundle(project, "bundle"); err == nil {
		t.Fatal("unactivated package bundle was available")
	}
	if err := SetInstalledEnabled(project, "bundle", true); err != nil {
		t.Fatal(err)
	}
	payload := `{"plugins":[]}`
	if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	data, root, err := InstalledProfileBundle(project, "bundle")
	if err != nil || string(data) != payload || root != dir {
		t.Fatalf("bundle = %s, root %q, err %v", data, root, err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escaped.json")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"escaped.json", outside, "../outside.json", "profile.yaml", ""} {
		m.HarnessBundle = rel
		write()
		if _, _, err := InstalledProfileBundle(project, "bundle"); err == nil {
			t.Fatalf("accepted bundle path %q", rel)
		}
	}
	m.HarnessBundle = "profile.json"
	write()
	if err := SetInstalledEnabled(project, "bundle", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstalledProfileBundle(project, "bundle"); err == nil {
		t.Fatal("disabled package contributed a bundle")
	}
}

func TestRemoteInstallValidatesBeforePublishing(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	repo := t.TempDir()
	bin := t.TempDir()
	git := "#!/bin/sh\nfor arg do dest=$arg; done\nmkdir \"$dest\" && cp \"$TEST_PLUGIN_SOURCE/plugin.json\" \"$dest/plugin.json\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(git), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_PLUGIN_SOURCE", repo)
	m := ManifestV2{Name: "actual-plugin", Version: "1.0.0", Tools: []ManifestTool{{Name: "hello", Command: "cat"}}}
	if err := WriteManifestV2(repo, &m); err != nil {
		t.Fatal(err)
	}
	const url = "https://example.invalid/source"
	if _, err := cloneAndInstallPlugin(url, "different-package"); err == nil {
		t.Fatal("marketplace install accepted a mismatched package")
	}
	dest := filepath.Join(pluginsDir(), m.Name)
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("unvalidated package became visible", err)
	}
	if err := NewDynamicPluginManager(nil, nil, nil).InstallFromGitHub(url); err != nil {
		t.Fatal(err)
	}
	m.Version = "2.0.0"
	if err := WriteManifestV2(repo, &m); err != nil {
		t.Fatal(err)
	}
	if _, err := cloneAndInstallPlugin(url, m.Name); err == nil {
		t.Fatal("remote install overwrote an existing package")
	}
	got, err := LoadManifest(dest)
	if err != nil || got.Version != "1.0.0" {
		t.Fatalf("original package changed: %+v, %v", got, err)
	}
}
