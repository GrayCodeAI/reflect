package validation

import (
	"os/exec"
	"strings"
	"testing"
)

func TestAfterEditReportsWhatTheEditBroke(t *testing.T) {
	for name, tc := range map[string]struct {
		path, before, after string
		needs               string // the program that checks this language
		want                string // "" if there is nothing to report
	}{
		"go":                         {"a.go", "package a\n", "package a\n\nfunc f() {\n", "", "a.go:3: expected '}'"},
		"go, name from another file": {"a.go", "package a\n", "package a\n\nvar x = defined + elsewhere\n", "", ""},
		"go, unused import":          {"a.go", "package a\n", "package a\n\nimport \"os\"\n", "", ""},
		"go, new file":               {"a.go", "", "package a\n\nfunc {\n", "", "a.go:3:"},
		"go, broken before":          {"a.go", "package {{.Name}}\n", "package {{.Name}}\n\nvar x int\n", "", ""},
		"go, path with a space":      {"/my project/a.go", "", "package a\n}\n", "", "a.go:2:"},
		"python":                     {"a.py", "x = 1\n", "def f(:\n  pass\n", "python3", "a.py:1:"},
		"python, fine":               {"a.py", "", "import nothing_installed\n", "python3", ""},
		"js":                         {"a.js", "", "const a = 1\nfunction f( {\n", "node", "a.js:3: SyntaxError: Unexpected end of input"},
		"js, script":                 {"a.js", "", "const a = require('a')\nmodule.exports = a\n", "node", ""},
		"js, module":                 {"a.js", "", "import a from 'a'\nexport const b = await a()\n", "node", ""},
		"js, broken module":          {"a.js", "", "import a from 'a'\nconst b = (\n", "node", "a.js:3: SyntaxError"},
		"js, jsx":                    {"a.js", "", "export const A = () => <p>hi</p>\n", "node", ""},
		"mjs":                        {"a.mjs", "", "export const = 1\n", "node", "a.mjs:1: SyntaxError"},
		"shell":                      {"a.sh", "", "if true; then\n", "bash", "a.sh:2: syntax error"},
		"shell, fine":                {"a.sh", "", "if true; then echo; fi\n", "bash", ""},
		"typescript":                 {"a.tsx", "", "const a = (\n", "", ""},
		"no extension":               {"Makefile", "", "all:\n", "", ""},
		"deleted":                    {"a.go", "package a\n", "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath(tc.needs); tc.needs != "" && err != nil {
				t.Skip(err)
			}
			got := NewLintLoop().AfterEdit(t.Context(), tc.path, tc.before, tc.after)
			if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// An agent that doesn't get it right in three attempts won't in a fourth.
func TestAfterEditRepeatsItselfOnlySoOften(t *testing.T) {
	ll := NewLintLoop()
	const good, bad = "package a\n", "package a\n}\n"
	for i := range 5 {
		if got := ll.AfterEdit(t.Context(), "a.go", bad, bad); i == 0 && got != "" {
			t.Fatal("reported an error that was there before the first edit")
		}
	}
	reports := func(edits int) (n int) {
		before := good
		for range edits {
			if ll.AfterEdit(t.Context(), "a.go", before, bad) != "" {
				n++
			}
			before = bad
		}
		return n
	}
	if n := reports(5); n != 3 {
		t.Errorf("%d reports, want 3", n)
	}
	if ll.AfterEdit(t.Context(), "a.go", bad, good) != "" {
		t.Error("reported a correct file")
	}
	if n := reports(1); n != 1 {
		t.Error("a new error in the corrected file was not reported")
	}
	ll.Enabled = false
	if ll.AfterEdit(t.Context(), "b.go", good, bad) != "" {
		t.Error("reported although it is off")
	}
}
