package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestTheProgramToolUsesSessionPolicyForEveryNestedCall(t *testing.T) {
	workspace := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_PROFILE", "default")
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	program, err := os.ReadFile(filepath.Join("..", "testdata", "program", "invoke.b64"))
	if err != nil {
		t.Fatal(err)
	}
	patch := filepath.Join(t.TempDir(), "program.json")
	if err := os.WriteFile(patch, []byte(`{"plugins":[{"id":"program","plugin":"program.wasm","config":{"tools":["Read","Write"],"max_calls":2}},{"id":"tools.mcp","enabled":false},{"id":"tools.host","enabled":false},{"id":"tools.installed","enabled":false}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := harnessPatches
	harnessPatches = []string{patch}
	t.Cleanup(func() { harnessPatches = previous })
	plan, err := resolveHarnessPlan()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registryForWorkspace(plan, reflectconfig.Settings{}, workspace)
	if err != nil {
		t.Fatal(err)
	}
	eager, _ := selectedNativeTools(plan)
	if findToolBySpec(eager, "RunCode") == nil || !reg.IsModelVisible("RunCode") {
		t.Fatal("program tool missing from model surface")
	}
	sess := engine.NewSessionWithClient(engine.OfflineChatClient(), "offline", "diagnostic", "test", reg, false)
	sess.SetWorkingDir(workspace)
	sess.SetAllowedDirs([]string{workspace})
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	var seen []string
	sess.Tools().Pipeline().Register(tool.StagePreExecute, tool.InterceptFn(func(_ context.Context, req tool.ToolRequest, _ *tool.ToolResult, next func() error) error {
		seen = append(seen, req.Call.Name)
		if req.Call.Name == "Write" {
			return fmt.Errorf("test policy rejected Write")
		}
		return next()
	}))
	path := filepath.Join(workspace, "input.txt")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name, expected string
		failure        bool
	}{
		{"Read", "before", false}, {"Write", "test policy rejected Write", true},
	} {
		input := map[string]any{"file_path": path}
		if step.name == "Write" {
			input["content"] = "after"
		}
		out, failed := sess.Tools().ExecuteRegistered(t.Context(), types.ToolCall{
			ID: "outer-" + step.name, Name: "RunCode", Arguments: map[string]any{
				"module": strings.TrimSpace(string(program)),
				"input":  map[string]any{"name": step.name, "arguments": input},
			},
		}, nil)
		var response struct {
			Output string
			Failed bool
		}
		if failed || json.Unmarshal([]byte(out), &response) != nil || !strings.Contains(response.Output, step.expected) || response.Failed != step.failure {
			t.Fatalf("program calling %s returned %q (failure %v)", step.name, out, failed)
		}
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "before" || strings.Join(seen, ",") != "RunCode,Read,RunCode,Write" {
		t.Fatalf("policy or dispatch mismatch: calls %v, file %q, err %v", seen, body, err)
	}
}

func TestProgramProfileRejectsInvalidLimitsAndRecursiveBinding(t *testing.T) {
	for _, config := range []string{`{}`, `{"tools":["RunCode"]}`, `{"tools":["Read","Read"]}`, `{"tools":["Read"],"max_calls":0}`, `{"tools":["Read"],"max_calls":129}`} {
		if _, err := programTool([]byte(config)); err == nil {
			t.Fatalf("accepted invalid program config %s", config)
		}
	}
}
