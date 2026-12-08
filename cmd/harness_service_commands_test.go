package cmd

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

func TestPluginServicesSlashCommand(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	previous := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(previous) })
	var closed []string
	cleanup := func(name string) func() error {
		return func() error {
			closed = append(closed, name)
			return nil
		}
	}
	service := func(name string, requires ...string) engine.HarnessPlugin {
		return engine.HarnessPlugin{Name: name, Requires: requires, Service: func(_ context.Context, scope *services.Scope) (any, error) {
			return name, scope.OnClose(cleanup(name))
		}}
	}
	model := engine.HarnessPlugin{
		Name: "model.custom", Requires: []string{"app.adapter"},
		Model: func(b engine.ModelBinding) engine.ModelBinding { return b },
		Setup: func(_ context.Context, s *services.Scope) error { return s.OnClose(cleanup("model")) },
	}
	plugins := []engine.HarnessPlugin{
		service("clock"), service("sibling", "app.clock"), service("adapter", "app.clock"), model,
		service("pool"), service("client", "app.pool"),
	}
	slots := []profile.Slot{{ID: "model", Kind: "model", Plugin: "model.relay"}, fixedSlot("command.exec"), fixedSlot("slash.plugins"), fixedSlot("slash.plugin")}
	bindings := []profile.Binding{
		{ID: "app.clock", Plugin: "clock"},
		{ID: "app.sibling", Plugin: "sibling"},
		{ID: "app.adapter", Plugin: "adapter"},
		{ID: "model", Plugin: model.Name},
		{ID: "app.pool", Plugin: "pool"},
		{ID: "app.client", Plugin: "client"},
	}
	m := &chatModel{}
	dispatch := func(command, role, want string) string {
		t.Helper()
		m.handleCommand(command)
		message := m.messages[len(m.messages)-1]
		if message.role != role || !strings.Contains(message.content, want) {
			t.Fatalf("%s: got %s %q, expected %s containing %q", command, message.role, message.content, role, want)
		}
		return message.content
	}
	dispatch("/plugins services", "system", "No harness services are active.")
	dispatch("/plugins unload app.clock", "error", "no harness services are active")
	err := withNativeHarness(plugins, func() error {
		layers := []profile.Layer{{Plugins: bindings}}
		plan, err := profile.Resolve(slots, nativeHarnessProviders(), layers)
		if err != nil {
			return err
		}
		specs, err := nativeServiceSpecs(plan, nativeRegistry.Load().definitions)
		if err != nil {
			return err
		}
		if err := mountCommandHarness(execCmd, plan, specs); err != nil {
			return err
		}
		checkBrowserServices := func(wantPool bool) {
			t.Helper()
			inventory, err := browserInventory()
			if err != nil {
				t.Fatal(err)
			}
			active := make(map[string]bool)
			for _, row := range inventory.Bindings {
				active[row.Slot] = true
			}
			if active["app.pool"] != wantPool || active["app.client"] != wantPool || !active["app.clock"] {
				t.Fatalf("browser inventory during service lifecycle: %v", active)
			}
		}
		checkBrowserServices(true)
		dispatch("/plugins", "system", pluginsSummary(nil))
		list := dispatch("/plugins services", "system", "app.pool (pool)")
		if !strings.Contains(list, "app.clock (clock)") || strings.Contains(list, "model.custom") {
			t.Fatalf("unexpected service list: %s", list)
		}
		dispatch("/plugins unload", "error", "/plugins unload ID")
		dispatch("/plugins unload app.unknown", "error", "inactive or unknown")
		for _, id := range []string{"app.clock", "app.adapter", "model"} {
			dispatch("/plugins unload "+id, "error", `host component "model"`)
		}
		if len(closed) != 0 {
			t.Fatalf("rejected unload ran disposers: %v", closed)
		}
		dispatch("/plugin unload app.pool", "system", "app.pool, app.client")
		checkBrowserServices(false)
		if !slices.Equal(closed, []string{"client", "pool"}) {
			t.Fatalf("independent services closed in wrong order: %v", closed)
		}
		list = dispatch("/plugins services", "system", "app.sibling")
		if strings.Contains(list, "app.pool") || strings.Contains(list, "app.client") || !plan.Enabled("app.pool") {
			t.Fatalf("live statuses did not diverge from the unmodified profile: %s", list)
		}
		dispatch("/plugins unload app.client", "error", "inactive or unknown")
		off := false
		disabled, err := profile.Resolve(slots, nativeHarnessProviders(), append(layers, profile.Layer{Plugins: []profile.Binding{{ID: "slash.plugins", Enabled: &off}}}))
		if err != nil {
			return err
		}
		mountedHarness.Store(&disabled)
		dispatch("/plugins unload app.sibling", "error", "disabled")
		dispatch("/plugin unload app.sibling", "error", "disabled")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(closed) != len(plugins) || slices.Index(closed, "model") > slices.Index(closed, "adapter") || closed[len(closed)-1] != "clock" {
		t.Fatalf("host dependency teardown on exit: %v", closed)
	}
}
