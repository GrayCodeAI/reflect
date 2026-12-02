package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

func TestChatReloadReadsOneChangedServiceAndRespectsSessionRealms(t *testing.T) {
	config := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", config)
	t.Setenv("REFLECT_PROFILE", "default")
	previous := mountedHarness.Swap(nil)
	t.Cleanup(func() { mountedHarness.Store(previous) })
	dir := filepath.Join(config, "harness")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(chosen, other string) {
		t.Helper()
		data := fmt.Sprintf(`{"plugins":[{"id":"team.first","plugin":"test.clock","config":%q},{"id":"team.second","plugin":"test.clock","config":%q}]}`, chosen, other)
		if err := os.WriteFile(filepath.Join(dir, "patch.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("old", "sibling")
	var starts, stops []string
	plugin := engine.HarnessPlugin{
		Name: "test.clock", ValidateConfig: func(b json.RawMessage) error { return json.Unmarshal(b, new(string)) },
		Service: func(_ context.Context, s *services.Scope) (any, error) {
			var v string
			if err := json.Unmarshal(s.Config(), &v); err != nil {
				return nil, err
			}
			starts = append(starts, v)
			return v, s.OnClose(func() error { stops = append(stops, v); return nil })
		},
	}
	err := withNativeHarness([]engine.HarnessPlugin{plugin}, func() error {
		boot, err := composeHarness(installedHarnessBundle, false)
		if err != nil {
			return err
		}
		if err := mountCommandHarness(execCmd, boot.plan, boot.services); err != nil {
			return err
		}
		m := &chatModel{}
		dispatch := func(command, role, want string) {
			t.Helper()
			m.handleCommand(command)
			msg := m.messages[len(m.messages)-1]
			if msg.role != role || !strings.Contains(msg.content, want) {
				t.Fatalf("%s => %s %q", command, msg.role, msg.content)
			}
		}
		child, err := MountSessionRealm("agent-1", []string{"team.first"})
		if err != nil {
			return err
		}
		dispatch("/plugins realms", "system", "agent-1")
		write("current", "pending")
		dispatch("/plugins reload team.first", "error", "delegated to active realm")
		if err := child.Close(); err != nil {
			return err
		}
		dispatch("/plugins realms", "system", "No harness realms")
		dispatch("/plugin reload team.first", "system", "Reloaded team.first")
		if string(mountedHarness.Load().Config("team.first")) != `"current"` ||
			string(mountedHarness.Load().Config("team.second")) != `"sibling"` ||
			!slices.Equal(starts, []string{"old", "sibling", "current"}) || !slices.Equal(stops, []string{"old"}) {
			t.Fatalf("incorrect row update: starts=%v, stops=%v", starts, stops)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stops, []string{"old", "current", "sibling"}) {
		t.Fatalf("replacement disposal order: %v", stops)
	}
}
