package cmd

import (
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestMissionHarnessRestrictsRoleTools(t *testing.T) {
	off := false
	for _, tc := range []struct {
		name    string
		binding profile.Binding
		want    int
	}{
		{"role allowlist", profile.Binding{ID: "tool.Read", Enabled: &off}, 1},
		{"empty tools", profile.Binding{ID: "tools", Plugin: "tools.empty"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slots := append(engine.HarnessSlots(), toolPluginSlots()...)
			alternatives := append(engine.HarnessAlternatives(), toolPluginAlternatives()...)
			p, err := profile.Resolve(slots, alternatives, []profile.Layer{{Plugins: []profile.Binding{
				{ID: "model", Plugin: "model.offline"}, tc.binding,
			}}})
			if err != nil {
				t.Fatal(err)
			}
			factory := missionSessionFactory(reflectconfig.Settings{}, p)
			s, err := factory(t.Context(), "unused", "unused", "", []tool.Tool{tool.FileReadTool{}, tool.GrepTool{}})
			if err != nil {
				t.Fatal(err)
			}
			if s.Provider() != "offline" || len(s.Tools().Registry().PrimaryTools()) != tc.want {
				t.Fatalf("wrong worker surface: %q %v", s.Provider(), s.Tools().Registry().PrimaryTools())
			}
			for _, name := range []string{"Bash", "Write", "Read", "file_read"} {
				if _, ok := s.Tools().Registry().Get(name); ok {
					t.Errorf("worker unexpectedly mounted %q", name)
				}
			}
		})
	}
}
