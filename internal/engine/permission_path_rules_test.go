package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// The paths of a call are absolute when the rules are checked, whatever the
// model wrote. A rule has to know the file by all its names.
func TestPathRulesHoldForRealCalls(t *testing.T) {
	const runs, denied, asks = "runs", "denied", "asks"
	edit := map[string]interface{}{"old_str": "one", "new_str": "two"}
	write := map[string]interface{}{"content": "x"}
	s := NewSession("", "", "test", tool.NewRegistry(tool.FileReadTool{}, tool.FileWriteTool{}, tool.FileEditTool{}, tool.MultiEditTool{}))
	for _, tt := range []struct {
		allow, deny, never string
		tool, path         string
		args               map[string]interface{}
		want               string
	}{
		{never: "Write(*.lock)", tool: "Write", path: "go.lock", args: write, want: denied},
		{never: "write(go.lock)", tool: "Write", path: "./go.lock", args: write, want: denied},
		{deny: "Edit(src/**)", tool: "Edit", path: "src/a/b.go", args: edit, want: denied},
		{deny: "Edit(src/**/*.go)", tool: "Edit", path: "ROOT/src/a/b.go", args: edit, want: denied},
		{deny: "Edit(src/**)", tool: "Edit", path: "link/b.go", args: edit, want: denied},
		{deny: "Edit(link/**)", tool: "Edit", path: "link/b.go", args: edit, want: denied},
		{deny: "Read(/**/src/a/*)", tool: "Read", path: "src/a/b.go", want: denied},
		{deny: "MultiEdit(*.go)", tool: "MultiEdit", path: "src/a/b.go", args: map[string]interface{}{"edits": []interface{}{edit}}, want: denied},
		{deny: "Edit(src/**)", tool: "Edit", path: "lib/src/c.go", args: edit, want: runs},

		{allow: "Write(*.md)", tool: "Write", path: "docs/new.md", args: write, want: runs},
		{allow: "Edit(src/**)", tool: "Edit", path: "src/a/b.go", args: edit, want: runs},
		{allow: "Read(src/**)", tool: "Read", path: "src/a/b.go", want: runs},
		{allow: "Write(src/**)", tool: "Write", path: "src/../go.lock", args: write, want: asks},
		{allow: "Edit(link/**)", tool: "Edit", path: "link/b.go", args: edit, want: asks},
	} {
		root := t.TempDir()
		for _, file := range []string{"src/a/b.go", "lib/src/c.go"} {
			if err := os.MkdirAll(filepath.Join(root, filepath.Dir(file)), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, file), []byte("one\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink("src/a", filepath.Join(root, "link")); err != nil {
			t.Skip(err)
		}
		s.Tools().SetWorkingDir(root)
		s.PermSvc().SetAllowedDirs([]string{root})
		s.PermSvc().SetNeverAllow([]string{tt.never})
		s.PermSvc().ReplaceSessionRules([]string{tt.allow}, []string{tt.deny})
		s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
		if tt.allow != "" {
			s.PermSvc().SetAutonomy(safety.AutonomyManual)
		}
		asked := false
		s.PermSvc().SetPermissionFn(func(req safety.PermissionRequest) {
			asked = true
			req.Response <- false
		})

		args := map[string]interface{}{"path": strings.Replace(tt.path, "ROOT", root, 1)}
		for key, value := range tt.args {
			args[key] = value
		}
		got := runs
		result := executeTestTool(t, s, tt.tool, args)
		if asked {
			got = asks
		} else if result.isErr {
			got = denied
		}
		if got != tt.want {
			t.Errorf("allow %q, deny %q, never %q: %s %s %s, want it %s (%s)", tt.allow, tt.deny, tt.never, tt.tool, tt.path, got, tt.want, result.output)
		}
	}
}
