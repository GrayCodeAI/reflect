package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// The model believes what it reads after an edit. A name from another file of
// the package is no error, and a real error is reported once.
func TestEditsAreCheckedForTheirSyntax(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // needs no Go toolchain
	dir := t.TempDir()
	for name, text := range map[string]string{
		"limit.go": "package shop\n\nconst limit = 10\n",
		"price.go": "package shop\n\nfunc bulk(n int) bool {\n\treturn n > 5\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := NewSession("", "", "test", tool.NewRegistry(tool.FileEditTool{}, tool.FileReadTool{}))
	s.Tools().SetWorkingDir(dir)
	s.PermSvc().SetAllowedDirs([]string{dir})
	s.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	edit := func(old, text string) string {
		if read := executeTestTool(t, s, "Read", map[string]any{"path": "price.go"}); read.isErr {
			t.Fatal(read.output)
		}
		result := executeTestTool(t, s, "Edit", map[string]any{"path": "price.go", "old_str": old, "new_str": text})
		if result.isErr {
			t.Fatal(result.output)
		}
		return result.output
	}
	if got := edit("n > 5", "n >= limit"); strings.Contains(got, "error") || strings.Contains(got, "undefined") {
		t.Errorf("a correct edit came back with %q", got)
	}
	if got := edit("n >= limit", "n >= (limit"); strings.Count(got, "syntax error") != 1 || !strings.Contains(got, "price.go:4: expected ')'") {
		t.Errorf("a broken edit came back with %q", got)
	}
}
