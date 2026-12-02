package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/daemon"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/intelligence/memory"
	"github.com/GrayCodeAI/reflect/internal/permissions"
	"github.com/GrayCodeAI/reflect/internal/permissions/stableid"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

func TestDaemonComposesServicesForEachRequestedWorkspace(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", configDir)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
	t.Setenv("REFLECT_PROFILE", "default")
	if err := os.MkdirAll(filepath.Join(configDir, "harness"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "harness", "patch.json"), []byte(`{"plugins":[{"id":"model","plugin":"model.offline"},{"id":"tool.LSP","enabled":false},{"id":"tools.mcp","enabled":false}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := resolveHarnessPlan()
	if err != nil {
		t.Fatal(err)
	}
	previous := mountedHarness.Swap(&plan)
	t.Cleanup(func() { mountedHarness.Store(previous) })
	previousDirs := addDirs
	addDirs = []string{"relative-extra"}
	t.Cleanup(func() { addDirs = previousDirs })
	additionalDir, err := filepath.Abs("relative-extra")
	if err != nil {
		t.Fatal(err)
	}
	factory := daemonSessionFactory(reflectconfig.Settings{}, nil, nil)
	trusted, revoked := t.TempDir(), t.TempDir()
	folders, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	for _, cwd := range []string{trusted, revoked} {
		if err := folders.Trust(cwd, "test"); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(cwd, ".reflect", "plugins", "workspace")
		m := plugin.ManifestV2{Name: "workspace", Version: "1.0.0", Tools: []plugin.ManifestTool{{Name: "local", Command: "cat"}}, Hooks: []plugin.ManifestHook{{Event: "pre_query", Command: "touch fired"}}}
		if err := plugin.WriteManifestV2(dir, &m); err != nil {
			t.Fatal(err)
		}
		if err := plugin.SetInstalledEnabled(cwd, m.Name, true); err != nil {
			t.Fatal(err)
		}
		store := permissions.NewStableRuleStore(permissions.DefaultStableRulesPath(cwd))
		if _, ok := store.Remember(stableid.KindCommand, "command\x00test", cwd, stableid.Allow); !ok {
			t.Fatal("persist exact rule")
		}
		if err := memory.NewAutoMemory(cwd).Write("MEMORY", cwd); err != nil {
			t.Fatal(err)
		}
	}
	if err := folders.Untrust(revoked); err != nil {
		t.Fatal(err)
	}

	for _, cwd := range []string{revoked, trusted} {
		s, err := factory(daemon.ChatRequest{CWD: cwd})
		if err != nil {
			t.Fatal(err)
		}
		if s.WorkingDir() != cwd || !strings.Contains(s.Persistence().System(), "Working directory: "+cwd) {
			t.Fatalf("workspace was lost for %q", cwd)
		}
		if allowed := s.PermSvc().AllowedDirs(); len(allowed) != 1 || allowed[0] != additionalDir {
			t.Fatalf("allowed directories rebound to request: %v", allowed)
		}
		if rules := s.PermSvc().ListExact(); len(rules) != 1 || rules[0].DisplayIdentity != cwd {
			t.Fatalf("rules for %s = %+v", cwd, rules)
		}
		if m := s.MemorySvc().Enhanced(); m == nil || !strings.Contains(m.Auto.LoadStartup(), cwd) {
			t.Fatalf("wrong memory for %s", cwd)
		}
		if _, err := os.Stat(filepath.Join(storage.ProjectStateDir(cwd), "snapshots", ".git")); err != nil {
			t.Fatal(err)
		}
		if _, found := s.Tools().Registry().Get("plugin__workspace__local"); found != (cwd == trusted) {
			t.Fatalf("wrong installed tool set for %s", cwd)
		}
		s.Persistence().AddMessage("user", "Inspect the workspace")
		ctx := hooks.WithRegistry(t.Context(), hooks.NewRegistry())
		events, err := s.Stream(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for range events {
		}
		if err := hooks.WaitAsync(ctx); err != nil {
			t.Fatal(err)
		}
		_, err = os.Stat(filepath.Join(cwd, ".reflect", "plugins", "workspace", "fired"))
		if cwd == trusted && err != nil {
			t.Fatalf("trusted hook: %v", err)
		}
		if cwd == revoked && !os.IsNotExist(err) {
			t.Fatalf("revoked hook ran: %v", err)
		}
	}
}
