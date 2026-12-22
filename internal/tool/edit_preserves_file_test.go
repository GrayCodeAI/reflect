package tool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// editFile runs one tool call on a file with the given content and returns
// what is on disk afterwards.
func editFile(t *testing.T, edit Tool, content string, args map[string]any) (string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	args["path"] = path
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	_, execErr := edit.Execute(testCtx(), input)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), execErr
}

func TestEditFuzzyMatchChangesOnlyTheMatchedText(t *testing.T) {
	tests := []struct {
		name, content, oldStr, newStr, want string
	}{
		{
			"a longer line contains the matched one",
			"func a() {\n\t\treturn nil, err\n}\nfunc b() {\n\treturn nil\n}\n",
			"  return nil", "  return errB",
			"func a() {\n\t\treturn nil, err\n}\nfunc b() {\n\treturn nil\n}\n",
		},
		{
			"indentation in front of the match stays",
			"def f():\n        x = g(a, b)\n        y = 1\n",
			"x = g(a,  b)", "x = h(a)",
			"def f():\n        x = h(a)\n        y = 1\n",
		},
		{
			"indentation in front of a block stays",
			"def f():\n    if a:\n        if b:\n            c()\n",
			"if b:\n    c()", "if b:\n    d()",
			"def f():\n    if a:\n        if b:\n            d()\n",
		},
	}
	for _, tt := range tests {
		got, err := editFile(t, FileEditTool{}, tt.content, map[string]any{"old_str": tt.oldStr, "new_str": tt.newStr})
		if got != tt.want {
			t.Errorf("%s: err=%v\n got %q\nwant %q", tt.name, err, got, tt.want)
		}
		if err == nil && got == tt.content {
			t.Errorf("%s: reported success without a change", tt.name)
		}
	}
}
