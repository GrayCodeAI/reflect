//go:build !cgo

package tool

import (
	"encoding/json"
	"strings"
	"testing"
)

type codeMatchResp struct {
	FilesScanned int `json:"files_scanned"`
	Matches      int `json:"matches"`
	Hits         []struct {
		File      string   `json:"file"`
		StartLine int      `json:"start_line"`
		EndLine   int      `json:"end_line"`
		Captures  []string `json:"captures"`
		Snippet   string   `json:"snippet"`
	} `json:"hits"`
}

func execCodeMatch(t *testing.T, pattern, root, language string) (codeMatchResp, string) {
	t.Helper()
	input := `{"pattern":` + codeMatchJSONString(pattern) + `,"path":` + codeMatchJSONString(root)
	if language != "" {
		input += `,"language":` + codeMatchJSONString(language)
	}
	input += `}`
	out, err := CodeMatchTool{}.Execute(testCtx(), json.RawMessage(input))
	if err != nil {
		t.Fatalf("Execute(pattern=%q language=%q): %v", pattern, language, err)
	}
	var resp codeMatchResp
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("decode %q: %v\n%s", pattern, err, out)
	}
	return resp, out
}

func codeMatchJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestCodeMatchPureGoAvailable(t *testing.T) {
	if !CodeMatchAvailable() {
		t.Fatal("CodeMatchAvailable must be true in pure-Go builds (Go queries via go/ast)")
	}
	status := CodeMatchBackendStatus()
	if !status.Wired || !strings.Contains(status.Detail, "go/ast") {
		t.Fatalf("CodeMatchBackendStatus = %+v, want wired naming go/ast", status)
	}
	if desc := (CodeMatchTool{}).Description(); strings.Contains(desc, "Unavailable in this build") {
		t.Fatalf("pure-Go CodeMatch description must not claim unavailable: %q", desc)
	}
}

func TestCodeMatchPureGoCallPattern(t *testing.T) {
	root := writeMatchTree(t, map[string]string{
		"svc/svc.go": "package svc\n\nvar note = \"Handler()\"\n\nfunc Run() {\n\tHandler(nil)\n\tpkg.Do()\n\tOther()\n}\n",
	})
	// Identifier callees only: pkg.Do is a selector call, and the string
	// literal must not produce a structural hit.
	resp, out := execCodeMatch(t, "(call_expression function: (identifier) @callee) @call", root, "go")
	if resp.Matches != 2 {
		t.Fatalf("identifier-call matches = %d, want 2 (Handler, Other)\n%s", resp.Matches, out)
	}
	for _, hit := range resp.Hits {
		if !codeMatchContains(hit.Captures, "callee") || !codeMatchContains(hit.Captures, "call") {
			t.Fatalf("hit captures = %v, want callee+call\n%s", hit.Captures, out)
		}
	}
}

func TestCodeMatchPureGoSelectorCallPattern(t *testing.T) {
	root := writeMatchTree(t, map[string]string{
		"svc/svc.go": "package svc\n\nfunc Run() {\n\tHandler(nil)\n\tpkg.Do()\n}\n",
	})
	resp, out := execCodeMatch(t, "(call_expression function: (selector_expression field: (field_identifier) @sel) @callee) @call", root, "go")
	if resp.Matches != 1 || !strings.Contains(out, `"sel"`) {
		t.Fatalf("selector-call matches = %d, want 1 capturing sel\n%s", resp.Matches, out)
	}
}

func TestCodeMatchPureGoTypeAndMethodPatterns(t *testing.T) {
	root := writeMatchTree(t, map[string]string{
		"model/model.go": "package model\n\ntype Config struct {\n\tName string\n}\n\ntype Server struct{}\n\nfunc (s *Server) Start() {}\nfunc Helper() {}\n",
	})
	resp, out := execCodeMatch(t, "(type_declaration (type_spec name: (type_identifier) @name) @spec) @decl", root, "go")
	if resp.Matches != 2 {
		t.Fatalf("type matches = %d, want 2\n%s", resp.Matches, out)
	}
	resp, out = execCodeMatch(t, "(method_declaration name: (identifier) @name) @method", root, "go")
	if resp.Matches != 1 || !strings.Contains(out, `"name"`) {
		t.Fatalf("method matches = %d, want 1 (Start only, Helper is a function)\n%s", resp.Matches, out)
	}
	// Struct field capture via the documented field_declaration shape.
	resp, out = execCodeMatch(t, "(struct_type (field_declaration name: (field_identifier) @name) @field) @struct", root, "go")
	if resp.Matches != 1 {
		t.Fatalf("struct field matches = %d, want 1\n%s", resp.Matches, out)
	}
}

func TestCodeMatchPureGoMalformedQueryErrors(t *testing.T) {
	root := t.TempDir()
	tool := CodeMatchTool{}
	for _, tc := range []struct {
		name    string
		pattern string
		want    string
	}{
		{"unbalanced", "((( not-a-query", "invalid pattern for go"},
		{"unknown node", "(frobnicate_declaration) @x", "unsupported node type"},
		{"unsupported field", "(function_declaration frobnicate: (identifier) @n) @f", "unsupported field"},
		{"quantifier", "(function_declaration)? @f", "unsupported character"},
		{"unterminated", "(function_declaration name: (identifier) @n", "unterminated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tool.Execute(testCtx(), json.RawMessage(
				`{"pattern":`+codeMatchJSONString(tc.pattern)+`,"path":`+codeMatchJSONString(root)+`,"language":"go"}`,
			))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("pattern %q error = %v, want containing %q", tc.pattern, err, tc.want)
			}
		})
	}
}

func TestCodeMatchPureGoNonGoLanguageHonestError(t *testing.T) {
	tool := CodeMatchTool{}
	for _, lang := range []string{"python", "typescript", "tsx"} {
		_, err := tool.Execute(testCtx(), json.RawMessage(
			`{"pattern":"(function_definition name: (identifier) @name) @fn","path":"`+t.TempDir()+`","language":"`+lang+`"}`,
		))
		if err == nil || !strings.Contains(err.Error(), "cgo") || !strings.Contains(err.Error(), lang) {
			t.Fatalf("language %s error = %v, want requires-cgo error naming the language", lang, err)
		}
	}
	// No explicit language + a python-shaped pattern: must error honestly,
	// not silently return zero matches over a tree that contains .py files.
	root := writeMatchTree(t, map[string]string{"svc.py": "def handler(req):\n    return req\n"})
	_, err := tool.Execute(testCtx(), json.RawMessage(
		`{"pattern":"(function_definition name: (identifier) @name) @fn","path":"`+root+`"}`,
	))
	if err == nil || !strings.Contains(err.Error(), "cgo") {
		t.Fatalf("auto-detect python pattern error = %v, want requires-cgo", err)
	}
}

func TestCodeMatchPureGoAutoDetectScansGoOnly(t *testing.T) {
	root := writeMatchTree(t, map[string]string{
		"a/a.go": "package a\nfunc Alpha() {}\n",
		"b/b.py": "def alpha():\n    pass\n",
	})
	resp, out := execCodeMatch(t, "(function_declaration name: (identifier) @name) @fn", root, "")
	if resp.Matches != 1 || resp.FilesScanned != 1 {
		t.Fatalf("auto-detect matches=%d scanned=%d, want 1/1 (Go file only)\n%s", resp.Matches, resp.FilesScanned, out)
	}
}

func codeMatchContains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
