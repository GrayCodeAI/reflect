package engine

import (
	"os"
	"path/filepath"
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
