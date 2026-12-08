package cmd

import (
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/plugin"
)

// Exercise stock CLI composition using the same manifest and executable shipped
// in the example. Each invocation receives its own graph and prompt reference.
func TestInstalledServiceProducesStockPrompt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Python example uses a Unix shebang")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("the example requires Python 3")
	}
	path, err := filepath.Abs("../examples/plugins/service-prompt")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	t.Setenv("REFLECT_PROFILE", "offline")
	if err := plugin.Install(path); err != nil {
		t.Fatal(err)
	}
	// Placing the service bindings directly in the profile also exercises
	// recovery when the profile references an as-yet inactive installation.
	patch := filepath.Join(path, "harness.json")
	oldPatches := harnessPatches
	harnessPatches = []string{patch}
	prev := mountedHarness.Swap(nil)
	t.Cleanup(func() { harnessPatches = oldPatches; mountedHarness.Store(prev) })
	if err := withNativeHarness(nil, func() error { return prepareHarness(execCmd) }); !errors.Is(err, plugin.ErrBundleUnavailable) {
		t.Fatalf("inactive service: %v", err)
	}
	if err := withNativeHarness(nil, func() error {
		if err := prepareHarness(pluginActivateCmd); err != nil {
			return err
		}
		return pluginActivateCmd.RunE(pluginActivateCmd, []string{"service-prompt"})
	}); err != nil {
		t.Fatal(err)
	}
	mountedHarness.Store(nil)
	err = withNativeHarness(nil, func() error {
		if err := prepareHarness(execCmd); err != nil {
			return err
		}
		if !nativeRegistry.Load().runtime.Load().Active("review.prompt") {
			t.Fatal("package service was not mounted")
		}
		text, err := buildSystemPrompt()
		if err != nil {
			return err
		}
		if !strings.Contains(text, "Give a concise code review") {
			t.Fatalf("unexpected prompt %q", text)
		}
		if _, err := livePluginServices([]string{"unload", "review.style"}); err == nil {
			t.Fatal("released service still required by active prompt")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetInstalledEnabled("", "service-prompt", false); err != nil {
		t.Fatal(err)
	}
	if err := withNativeHarness(nil, func() error { return prepareHarness(execCmd) }); !errors.Is(err, plugin.ErrBundleUnavailable) {
		t.Fatalf("deactivated service: %v", err)
	}
}
