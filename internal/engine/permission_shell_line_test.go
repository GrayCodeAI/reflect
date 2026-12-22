package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// executeTestTool runs one model tool call through the session, the way the
// agent loop does, and drains its events.
func executeTestTool(t *testing.T, s *Session, name string, args map[string]interface{}) toolExecResult {
	t.Helper()
	ch := make(chan StreamEvent, 64)
	go func() {
		for range ch {
		}
	}()
	defer close(ch)
	return s.executeSingleTool(context.Background(), types.ToolCall{ID: "call-1", Name: name, Arguments: args}, ch, 1, "")
}

// Semi-auto runs read-only commands without asking. A second command on the
// same line must not travel along with the first.
func TestSemiAutoAsksForACommandChainedToAReadOnlyOne(t *testing.T) {
	for _, line := range []string{"ls\nrm -r src", "ls & rm -r src", "ls | xargs rm -r"} {
		dir := t.TempDir()
		file := filepath.Join(dir, "src", "main.go")
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("package main\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := NewSession("", "", "test", tool.NewRegistry(tool.BashTool{}))
		s.Tools().SetWorkingDir(dir)
		s.PermSvc().SetAllowedDirs([]string{dir})
		s.PermSvc().SetAutonomy(safety.AutonomySemiAuto)
		asked := false
		s.PermSvc().SetPermissionFn(func(req safety.PermissionRequest) {
			asked = true
			req.Response <- false
		})
		result := executeTestTool(t, s, "Bash", map[string]interface{}{"command": line})
		if _, err := os.Stat(file); err != nil || !asked || !result.isErr {
			t.Errorf("%q: asked=%v failed=%v file error=%v; want a refused prompt and an untouched file (output %q)", line, asked, result.isErr, err, result.output)
		}
	}
}
