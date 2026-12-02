package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/spf13/cobra"
)

type sampleBundleTool struct{ name, alias string }

func (t sampleBundleTool) Name() string             { return t.name }
func (t sampleBundleTool) Aliases() []string        { return []string{t.alias} }
func (sampleBundleTool) Description() string        { return "A local text operation." }
func (sampleBundleTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (sampleBundleTool) Execute(context.Context, json.RawMessage) (string, error) {
	return "called", nil
}

func TestNativeToolBundleDispatchAuthorizationAndFiltering(t *testing.T) {
	toolset := []tool.Tool{sampleBundleTool{"WordCount", "count_words"}, sampleBundleTool{"LineCount", "count_lines"}}
	calls := 0
	var observedWorkspace string
	bundle := engine.HarnessPlugin{Name: "tools.local", Tools: func(_ context.Context, scope engine.ToolsContext) ([]tool.Tool, error) {
		calls++
		observedWorkspace = scope.Workspace
		return toolset, nil
	}}
	err := withNativeHarness([]engine.HarnessPlugin{bundle}, func() error {
		slots := append(engine.HarnessSlots(), toolPluginSlots()...)
		p, err := profile.Resolve(slots, nativeHarnessProviders(), []profile.Layer{{Plugins: []profile.Binding{{ID: "tools", Plugin: bundle.Name}}}})
		if err != nil {
			return err
		}
		old := mountedHarness.Swap(&p)
		defer mountedHarness.Store(old)
		tree := &cobra.Command{}
		var buf bytes.Buffer
		tree.SetOut(&buf)
		if err := printHarnessPlan(tree); err != nil {
			return err
		}
		var dumped struct{ Plugins []profile.Row }
		if err := json.Unmarshal(buf.Bytes(), &dumped); err != nil {
			return err
		}
		for _, row := range dumped.Plugins {
			if row.ID == "tool.Read" && row.Enabled {
				t.Fatal("tree reported a built-in tool mounted")
			}
		}
		if calls != 0 {
			t.Fatal("inspection started tools")
		}

		allow, deny, explicit := toolsFlag, disallowedToolsFlag, toolsFlagSet
		defer func() { toolsFlag, disallowedToolsFlag, toolsFlagSet = allow, deny, explicit }()
		toolsFlag, disallowedToolsFlag, toolsFlagSet = []string{"default"}, []string{"count_lines"}, true
		workspace := t.TempDir()
		reg, err := registryForWorkspace(p, reflectconfig.Settings{}, workspace)
		if err != nil || calls != 1 || observedWorkspace != workspace || len(reg.PrimaryTools()) != 1 {
			t.Fatalf("bundle mount failed: %v", err)
		}
		for _, n := range []string{"Read", "Bash", "LineCount", "count_lines"} {
			if _, ok := reg.Get(n); ok {
				t.Fatalf("unexpected tool %q", n)
			}
		}
		e, ok := reg.Get("count_words")
		if !ok || e.Name() != "WordCount" || !reg.IsModelVisible("WordCount") {
			t.Fatal("missing visible plugin tool")
		}

		s := engine.NewSessionWithClient(engine.OfflineChatClient(), "offline", "diagnostic", "", reg, false)
		if err := engine.ApplyHarnessPlan(s, p); err != nil {
			return err
		}
		for _, mode := range []engine.WorkMode{engine.WorkModeReview, engine.WorkModeAct} {
			if err := s.SetWorkMode(mode); err != nil {
				return err
			}
			if visible := reg.IsModelVisible("WordCount"); visible != (mode == engine.WorkModeAct) {
				t.Fatalf("work mode %s unexpectedly changed tool visibility to %v", mode, visible)
			}
		}
		s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
		asks := 0
		s.SetPermissionFn(func(r safety.PermissionRequest) { asks++; r.Response <- false })
		for _, n := range []string{"WordCount", "count_words"} {
			if permitted, _ := s.PermSvc().CheckTool(t.Context(), safety.ToolCallInfo{Name: n}); permitted {
				t.Fatalf("external tool %s bypassed approval", n)
			}
		}
		if asks != 2 {
			t.Fatalf("permission prompts=%d", asks)
		}
		for _, invalid := range []tool.Tool{
			sampleBundleTool{"Native", "File_Read"},
			sampleBundleTool{"pty_send", "alias"},
			sampleBundleTool{"Proposal", "local"},
			sampleBundleTool{"WordCount", "new_alias"},
			sampleBundleTool{"CountWords", "count_words"},
			(*sampleBundleTool)(nil),
		} {
			toolset = []tool.Tool{sampleBundleTool{"WordCount", "count_words"}, invalid}
			if _, err := registryForPlan(p, reflectconfig.Settings{}); err == nil {
				return fmt.Errorf("mounted invalid tool %v", invalid)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
