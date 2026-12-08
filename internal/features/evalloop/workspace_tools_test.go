package evalloop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestWorkspaceFilesStayInsideTrial(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	registry, err := NewWorkspaceRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, "../outside", ""} {
		for _, name := range []string{"read_file", "write_file"} {
			fileTool, _ := registry.Get(name)
			input, _ := json.Marshal(map[string]string{"path": path, "content": "changed"})
			if _, err := fileTool.Execute(t.Context(), input); err == nil {
				t.Errorf("%s accepted %q", name, path)
			}
		}
	}
	t.Run("symlink", func(t *testing.T) {
		if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
			t.Skipf("could not create symlink: %v", err)
		}
		for _, name := range []string{"read_file", "write_file"} {
			fileTool, _ := registry.Get(name)
			if _, err := fileTool.Execute(t.Context(), json.RawMessage(`{"path":"link","content":"changed"}`)); err == nil {
				t.Errorf("%s accepted symlink outside workspace", name)
			}
		}
	})
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "sentinel" {
		t.Fatalf("outside file: %q, %v", data, err)
	}
}

func TestScriptedClientCompletesTaskThroughSession(t *testing.T) {
	t.Chdir(t.TempDir())
	dir := t.TempDir()
	const source = "package example\n// Keep this unrelated line.\nimport \"strings\"\nfunc Normalize(input string) string { return strings.ToUpper(strings.TrimSpace(input)) }\n"
	path := filepath.Join(dir, "label.go")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	registry, err := NewWorkspaceRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.MaxTurns = 4
	rt := NewSessionRuntime(NewScriptedClient(), "scripted", "normalize-label", registry, cfg)
	result, err := rt.Run(t.Context(), dir, "Update label.go to return lowercase labels after trimming whitespace.")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Output, "Updated label.go") {
		t.Fatalf("expected completed edit, got %q; events: %+v", result.Output, result.Events)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != strings.Replace(source, "ToUpper", "ToLower", 1) {
		t.Fatalf("wrong edit %q, %v", data, err)
	}
	var messages []types.RelayMessage
	if err := json.Unmarshal(result.Transcript, &messages); err != nil {
		t.Fatal(err)
	}
	var results []string
	for _, m := range messages {
		for _, r := range m.ToolResults {
			if r.IsError {
				t.Fatalf("tool error: %s", r.Content)
			}
			results = append(results, r.ToolUseID)
		}
	}
	if strings.Join(results, ",") != readLabelID+","+writeLabelID {
		t.Fatalf("tool result sequence: %v", results)
	}
}
