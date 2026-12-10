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

func TestCodeMatchPureGoDescriptionsListNewPatterns(t *testing.T) {
	desc := (CodeMatchTool{}).Description()
	for _, want := range []string{"import_declaration", "assignment_statement", "var_spec", "composite_literal", "func_literal", "if_statement", "for_statement", "expression_switch_statement", "select_statement"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("pure-Go CodeMatch description must mention %q: %q", want, desc)
		}
	}
	schemaDesc := ""
	if props, ok := (CodeMatchTool{}).Parameters()["properties"].(map[string]interface{}); ok {
		if pat, ok := props["pattern"].(map[string]interface{}); ok {
			schemaDesc, _ = pat["description"].(string)
		}
	}
	for _, want := range []string{"import_spec", "const_spec", "short_var_declaration", "expression_list", "range_clause", "type_case", "communication_case", "receive_statement"} {
		if !strings.Contains(schemaDesc, want) {
			t.Fatalf("pattern schema description must mention %q: %q", want, schemaDesc)
		}
	}
}

func TestCodeMatchPureGoNewNodePatterns(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		pattern string
		want    int
	}{
		{
			name:    "import alias name and path",
			src:     "package demo\n\nimport (\n\t\"fmt\"\n\talias \"os\"\n)\n\nvar _, _ = fmt.Sprint, alias.Args\n",
			pattern: `(import_spec name: (identifier) @name path: (string_literal) @path) @spec`,
			want:    1,
		},
		{
			name:    "import spec list grouped",
			src:     "package demo\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nvar _, _ = fmt.Sprint, os.Args\n",
			pattern: `(import_declaration (import_spec_list (import_spec path: (string_literal) @p) @s) @l) @d`,
			want:    1,
		},
		{
			name:    "assignment direct elements",
			src:     "package demo\n\nfunc run() {\n\tx = y\n\tz := w\n}\n",
			pattern: `(assignment_statement left: (identifier) @l right: (identifier) @r) @s`,
			want:    1,
		},
		{
			name:    "short var direct elements",
			src:     "package demo\n\nfunc run() {\n\tx = y\n\tz := w\n}\n",
			pattern: `(short_var_declaration left: (identifier) @l right: (identifier) @r) @s`,
			want:    1,
		},
		{
			name:    "var spec root excludes const",
			src:     "package demo\n\nvar count = 3\n\nconst Limit = 10\n",
			pattern: `(var_spec name: (identifier) @n value: (int_literal) @v) @s`,
			want:    1,
		},
		{
			name:    "const spec root excludes var",
			src:     "package demo\n\nvar count = 3\n\nconst Limit = 10\n",
			pattern: `(const_spec name: (identifier) @n value: (int_literal) @v) @s`,
			want:    1,
		},
		{
			name:    "var spec list grouped",
			src:     "package demo\n\nvar (\n\ta = 1\n\tb = 2\n)\n",
			pattern: `(var_declaration (var_spec_list (var_spec name: (identifier) @n) @s) @l) @d`,
			want:    1,
		},
		{
			name:    "const spec under var declaration never matches",
			src:     "package demo\n\nvar count = 3\n",
			pattern: `(var_declaration (const_spec name: (identifier) @n) @s) @d`,
			want:    0,
		},
		{
			name:    "keyed element field spelling",
			src:     "package demo\n\ntype Point struct{ X int }\n\nvar p = Point{X: 1}\n",
			pattern: `(keyed_element key: (identifier) @k value: (int_literal) @v) @e`,
			want:    1,
		},
		{
			name:    "literal element root",
			src:     "package demo\n\nvar s = []int{\n\t7,\n\t8,\n}\n",
			pattern: `(literal_element (int_literal) @v) @e`,
			want:    2,
		},
		{
			name:    "index expression",
			src:     "package demo\n\nfunc run(xs []int) int {\n\treturn xs[0]\n}\n",
			pattern: `(index_expression operand: (identifier) @arr index: (int_literal) @i) @ix`,
			want:    1,
		},
		{
			name:    "slice expression",
			src:     "package demo\n\nvar xs = []int{1, 2, 3}\n\nvar ys = xs[1:2]\n",
			pattern: `(slice_expression operand: (identifier) @arr start: (int_literal) @s end: (int_literal) @e) @sl`,
			want:    1,
		},
		{
			name:    "type assertion expression",
			src:     "package demo\n\nfunc run(v interface{}) string {\n\ts, _ := v.(string)\n\treturn s\n}\n",
			pattern: `(type_assertion_expression operand: (identifier) @v type: (type_identifier) @t) @ta`,
			want:    1,
		},
		{
			name:    "unary expression",
			src:     "package demo\n\nvar n = -1\n",
			pattern: `(unary_expression operand: (int_literal) @v) @u`,
			want:    1,
		},
		{
			name:    "parenthesized expression",
			src:     "package demo\n\nvar n = (3)\n",
			pattern: `(parenthesized_expression (int_literal) @v) @p`,
			want:    1,
		},
		{
			name:    "true literal via assignment",
			src:     "package demo\n\nvar ok = true\n\nvar nope = false\n",
			pattern: `(assignment_statement right: (expression_list (true) @t)) @s`,
			want:    0, // var specs are not assignment statements
		},
		{
			name:    "true node in short var",
			src:     "package demo\n\nfunc run() {\n\tok := true\n\t_ = ok\n}\n",
			pattern: `(short_var_declaration right: (expression_list (true) @t)) @s`,
			want:    1,
		},
		{
			name:    "go statement",
			src:     "package demo\n\nfunc run() {\n\tgo worker()\n\tdefer cleanup()\n}\n",
			pattern: `(go_statement (call_expression function: (identifier) @callee) @call) @s`,
			want:    1,
		},
		{
			name:    "call arguments list",
			src:     "package demo\n\nfunc run() {\n\tf(1, 2)\n\tg()\n}\n",
			pattern: `(call_expression function: (identifier) @callee arguments: (argument_list (int_literal) @a) @args) @call`,
			want:    1,
		},
		{
			name:    "rune and float literals",
			src:     "package demo\n\nvar r = 'a'\n\nvar f = 1.5\n",
			pattern: `(rune_literal) @r`,
			want:    1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeMatchTree(t, map[string]string{"demo.go": tc.src})
			resp, out := execCodeMatch(t, tc.pattern, root, "go")
			if resp.Matches != tc.want {
				t.Fatalf("pattern %q matches = %d, want %d\n%s", tc.pattern, resp.Matches, tc.want, out)
			}
		})
	}
	// float_literal separately (rune pattern above must not also catch it).
	root := writeMatchTree(t, map[string]string{"demo.go": "package demo\n\nvar f = 1.5\n"})
	resp, out := execCodeMatch(t, `(float_literal) @f`, root, "go")
	if resp.Matches != 1 {
		t.Fatalf("float literal matches = %d, want 1\n%s", resp.Matches, out)
	}
}

func TestCodeMatchPureGoUnsupportedNewNodesHonestErrors(t *testing.T) {
	root := t.TempDir()
	tool := CodeMatchTool{}
	for _, tc := range []struct {
		name    string
		pattern string
		want    string
	}{
		{"value_spec does not exist", `(value_spec name: (identifier) @n) @s`, "unsupported node type"},
		{"assignment operator field", `(assignment_statement operator: (identifier) @o) @s`, "unsupported field"},
		{"binary operator field", `(binary_expression operator: (identifier) @o) @b`, "unsupported field"},
		{"import spec bogus field", `(import_spec bogus: (identifier) @x) @s`, "unsupported field"},
		{"invented node", `(service_statement) @s`, "unsupported node type"},
		{"switch_statement is not a bundled-grammar node", `(switch_statement) @s`, "unsupported node type"},
		{"range_statement is not a bundled-grammar node", `(range_statement) @s`, "unsupported node type"},
		{"case_clause is not a bundled-grammar node", `(case_clause) @s`, "unsupported node type"},
		{"statement_list is not a bundled-grammar node", `(statement_list) @s`, "unsupported node type"},
		{"goto_statement label field does not exist in bundled grammar", `(goto_statement label: (label_name) @l) @g`, "unsupported field"},
		{"break_statement label field does not exist in bundled grammar", `(break_statement label: (label_name) @l) @b`, "unsupported field"},
		{"continue_statement label field does not exist in bundled grammar", `(continue_statement label: (label_name) @l) @c`, "unsupported field"},
		{"labeled_statement statement field does not exist in bundled grammar", `(labeled_statement statement: (assignment_statement) @s) @ls`, "unsupported field"},
		{"for_statement init field invented", `(for_statement init: (identifier) @x) @s`, "unsupported field"},
		{"for_clause post field invented", `(for_clause post: (identifier) @x) @s`, "unsupported field"},
		{"if_statement bogus field", `(if_statement guard: (identifier) @x) @s`, "unsupported field"},
		{"expression_switch_statement body field does not exist", `(expression_switch_statement body: (block) @b) @s`, "unsupported field"},
		{"select_statement body field does not exist", `(select_statement body: (block) @b) @s`, "unsupported field"},
		{"type_switch_statement guard field invented", `(type_switch_statement guard: (identifier) @x) @s`, "unsupported field"},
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

// TestCodeMatchPureGoControlFlowPatterns covers pure-Go-only control-flow
// spellings and root candidate collection for the synthetic clause/receive
// wrappers. Shared grammar spellings are pinned by
// TestCodeMatchGoControlFlowParity in code_match_test.go (both builds).
func TestCodeMatchPureGoControlFlowPatterns(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		pattern string
		want    int
	}{
		{
			name:    "for_statement flattened clause fields",
			src:     "package demo\n\nfunc run() {\n\tfor i := 0; i < 3; i++ {\n\t\t_ = i\n\t}\n}\n",
			pattern: `(for_statement initializer: (short_var_declaration) @i condition: (binary_expression) @c update: (inc_statement) @u body: (block) @b) @f`,
			want:    1,
		},
		{
			name:    "for_statement flattened condition bare form",
			src:     "package demo\n\nfunc run() {\n\ti := 0\n\tfor i < 3 {\n\t\t_ = i\n\t}\n\t_ = i\n}\n",
			pattern: `(for_statement condition: (binary_expression) @c body: (block) @b) @f`,
			want:    1,
		},
		{
			// Pure-Go matcher semantics (pre-existing, batch D): a field
			// constraint binds the first matching target, so a capture
			// over a two-element list yields one hit here while the cgo
			// engine yields one hit per element. Parity patterns avoid
			// multi-element captures for this reason.
			name:    "range left multi-element first match wins",
			src:     "package demo\n\nvar xs []int\n\nfunc run() {\n\tfor k, v := range xs {\n\t\t_, _ = k, v\n\t}\n}\n",
			pattern: `(range_clause left: (expression_list (identifier) @k) @l right: (identifier) @x) @r`,
			want:    1,
		},
		{
			name:    "for_clause root",
			src:     "package demo\n\nfunc run() {\n\tfor i := 0; i < 3; i++ {\n\t\t_ = i\n\t}\n\tfor i := 0; ; {\n\t\t_ = i\n\t}\n}\n",
			pattern: `(for_clause condition: (binary_expression) @c) @cl`,
			want:    1,
		},
		{
			name:    "for_clause pattern does not match bare condition loop",
			src:     "package demo\n\nfunc run() {\n\ti := 0\n\tfor i < 3 {\n\t\t_ = i\n\t}\n\t_ = i\n}\n",
			pattern: `(for_statement (for_clause condition: (binary_expression) @c) @cl) @f`,
			want:    0,
		},
		{
			name:    "receive_statement root",
			src:     "package demo\n\nvar ch chan int\n\nfunc run() {\n\tselect {\n\tcase x := <-ch:\n\t\t_ = x\n\tcase ch <- 1:\n\t}\n}\n",
			pattern: `(receive_statement left: (expression_list (identifier) @x) @l right: (unary_expression) @r) @rec`,
			want:    1,
		},
		{
			name:    "default_case root under select",
			src:     "package demo\n\nvar ch chan int\n\nfunc run() {\n\tselect {\n\tcase <-ch:\n\tdefault:\n\t}\n}\n",
			pattern: `(default_case) @d`,
			want:    1,
		},
		{
			name:    "expression_case root excludes type cases",
			src:     "package demo\n\nfunc run(v interface{}) {\n\tswitch v.(type) {\n\tcase int:\n\t\t_ = v\n\t}\n\tswitch 1 {\n\tcase 1:\n\t}\n}\n",
			pattern: `(expression_case value: (expression_list (int_literal) @v) @l) @c`,
			want:    1,
		},
		{
			name:    "communication_case root send",
			src:     "package demo\n\nvar ch chan int\n\nfunc run() {\n\tselect {\n\tcase ch <- 42:\n\tdefault:\n\t}\n}\n",
			pattern: `(communication_case communication: (send_statement) @s) @c`,
			want:    1,
		},
		{
			name:    "if alternative is nested if",
			src:     "package demo\n\nfunc run() {\n\tif true {\n\t\t_ = 1\n\t} else if true {\n\t\t_ = 2\n\t} else {\n\t\t_ = 3\n\t}\n}\n",
			pattern: `(if_statement alternative: (if_statement) @inner) @outer`,
			want:    1,
		},
		{
			name:    "type switch value without alias",
			src:     "package demo\n\nfunc run(v interface{}) {\n\tswitch v.(type) {\n\tcase int:\n\t\t_ = v\n\t}\n}\n",
			pattern: `(type_switch_statement value: (identifier) @v) @s`,
			want:    1,
		},
		{
			name:    "expression_case under type switch never matches",
			src:     "package demo\n\nfunc run(v interface{}) {\n\tswitch v.(type) {\n\tcase int:\n\t\t_ = v\n\t}\n}\n",
			pattern: `(type_switch_statement (expression_case) @c) @s`,
			want:    0,
		},
		{
			name:    "range clause direct right element spelling",
			src:     "package demo\n\nvar xs []int\n\nfunc run() {\n\tfor v := range xs {\n\t\t_ = v\n\t}\n}\n",
			pattern: `(range_clause left: (identifier) @v right: (identifier) @x) @r`,
			want:    1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeMatchTree(t, map[string]string{"demo.go": tc.src})
			resp, out := execCodeMatch(t, tc.pattern, root, "go")
			if resp.Matches != tc.want {
				t.Fatalf("pattern %q matches = %d, want %d\n%s", tc.pattern, resp.Matches, tc.want, out)
			}
		})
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
