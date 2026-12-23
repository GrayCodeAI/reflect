package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// A refused call never ran. The model must not read that its edit has lint
// errors, or that other file permissions would get the work done.
func TestRefusedCallComesBackWithoutAdvice(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "main.go")
	if err := os.WriteFile(file, []byte("not go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewSession("", "", "test", tool.NewRegistry(tool.FileEditTool{}, tool.BashTool{}))
	s.Tools().SetWorkingDir(dir)
	s.PermSvc().SetAllowedDirs([]string{dir})
	s.PermSvc().SetAutonomy(safety.AutonomyManual)
	s.PermSvc().SetPermissionFn(func(req safety.PermissionRequest) { req.Response <- false })
	for name, args := range map[string]map[string]interface{}{
		"Edit": {"path": file, "old_str": "not", "new_str": "no"},
		"Bash": {"command": "touch made"},
	} {
		result := executeTestTool(t, s, name, args)
		if !result.isErr || result.output != "Permission denied by user." {
			t.Errorf("refused %s = %q, want only the refusal", name, result.output)
		}
	}
}

// Models also call tools by their aliases. The rules only know the names.
func TestRulesHoldForAliases(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "go.lock")
	if err := os.WriteFile(file, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewSession("", "", "test", tool.NewRegistry(tool.MultiEditTool{}, tool.JobsTool{}, tool.MonitorTool{}, tool.BatchTool{}, tool.OutlineTool{}))
	s.Tools().SetWorkingDir(dir)
	s.PermSvc().SetAllowedDirs([]string{dir})
	s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	s.PermSvc().SetNeverAllow([]string{"MultiEdit(*.lock)", "Jobs", "Monitor"})
	for name, args := range map[string]map[string]any{
		"multi_edit": {"path": "go.lock", "edits": []any{map[string]any{"old_str": "old", "new_str": "new"}}},
		"jobs":       {"action": "run", "command": "touch made"},
		"monitor":    {"command": "touch made"},
	} {
		if result := executeTestTool(t, s, name, args); !result.isErr || !strings.Contains(result.output, "personal ceiling") {
			t.Errorf("%s = %q, want it refused by the rule", name, result.output)
		}
	}
	if text, err := os.ReadFile(file); err != nil || string(text) != "old\n" {
		t.Errorf("the protected file is now %q (%v)", text, err)
	}
}
