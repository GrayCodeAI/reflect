package tool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeMatchTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCodeMatchGoFunctionPattern(t *testing.T) {
	if !codeMatchAvailable {
		t.Skip("CodeMatch unavailable in this build")
	}
	root := writeMatchTree(t, map[string]string{
		"a/a.go": "package a\n\n// helper comment mentioning Handler\nfunc Handler(w io.Writer) { }\n\nfunc ignored() {}\n",
	})
	out, err := CodeMatchTool{}.Execute(testCtx(), json.RawMessage(
		`{"pattern":"(function_declaration name: (identifier) @name) @fn","path":"`+root+`","language":"go"}`,
	))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var resp struct {
		Matches int `json:"matches"`
		Hits    []struct {
			File      string   `json:"file"`
			StartLine int      `json:"start_line"`
			Captures  []string `json:"captures"`
			Snippet   string   `json:"snippet"`
		} `json:"hits"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Matches != 2 {
		t.Fatalf("matches = %d (%s)", resp.Matches, out)
	}
	if len(resp.Hits[0].Captures) == 0 {
		t.Fatal("expected captures in hits")
	}
}

func TestCodeMatchCommentsDoNotFalsePositive(t *testing.T) {
	if !codeMatchAvailable {
		t.Skip("CodeMatch unavailable in this build")
	}
	root := writeMatchTree(t, map[string]string{
		"a/a.go": "package a\n\n// func fakeDeclaration name: (identifier)\nfunc Real() {}\n",
	})
	out, err := CodeMatchTool{}.Execute(testCtx(), json.RawMessage(
		`{"pattern":"(function_declaration name: (identifier) @n) @f","path":"`+root+`","language":"go","limit":10}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, `"start_line"`) != 1 {
		t.Fatalf("comment produced a structural match: %s", out)
	}
}

func TestCodeMatchPythonDef(t *testing.T) {
	if !codeMatchFullAvailable {
		t.Skip("Python CodeMatch requires a cgo build (tree-sitter grammars are linked at compile time); pure-Go builds are Go-only and this case is covered by the nocgo honest-error tests")
	}
	root := writeMatchTree(t, map[string]string{
		"svc.py": "def handler(req):\n    return req\n\nclass C:\n    def method(self):\n        pass\n",
	})
	out, err := CodeMatchTool{}.Execute(testCtx(), json.RawMessage(
		`{"pattern":"(function_definition name: (identifier) @name) @fn","path":"`+root+`","language":"python"}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Matches int `json:"matches"`
	}
	_ = json.Unmarshal([]byte(out), &resp)
	if resp.Matches != 2 { // handler + method
		t.Fatalf("python defs matched = %d (%s)", resp.Matches, out)
	}
}

func TestCodeMatchLanguageFilterAndLimit(t *testing.T) {
	if !codeMatchAvailable {
		t.Skip("CodeMatch unavailable in this build")
	}
	root := writeMatchTree(t, map[string]string{
		"x.go": "package x\nfunc A() {}\nfunc B() {}\nfunc C() {}\n",
	})
	out, err := CodeMatchTool{}.Execute(testCtx(), json.RawMessage(
		`{"pattern":"(function_declaration) @f","path":"`+root+`","language":"go","limit":2}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Matches   int  `json:"matches"`
		Truncated bool `json:"truncated"`
	}
	_ = json.Unmarshal([]byte(out), &resp)
	if resp.Matches != 2 || !resp.Truncated {
		t.Fatalf("limit not applied: matches=%d truncated=%v", resp.Matches, resp.Truncated)
	}
}

func TestCodeMatchInvalidPatternFailsBeforeWalk(t *testing.T) {
	root := t.TempDir()
	tool := CodeMatchTool{}
	_, err := tool.Execute(testCtx(), json.RawMessage(
		`{"pattern":"((( not-a-query","path":"`+root+`","language":"go"}`,
	))
	if err == nil {
		t.Fatal("invalid pattern must error before scanning")
	}
}

// execCodeMatchShared runs a Go query through the tool in whichever build
// is under test (cgo tree-sitter or pure-Go go/ast) and decodes the payload.
func execCodeMatchShared(t *testing.T, pattern, root string) (int, string) {
	t.Helper()
	patJSON, _ := json.Marshal(pattern)
	rootJSON, _ := json.Marshal(root)
	out, err := CodeMatchTool{}.Execute(testCtx(), json.RawMessage(
		`{"pattern":`+string(patJSON)+`,"path":`+string(rootJSON)+`,"language":"go"}`,
	))
	if err != nil {
		t.Fatalf("Execute(pattern=%q): %v", pattern, err)
	}
	var resp struct {
		Matches int `json:"matches"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("decode %q: %v\n%s", pattern, err, out)
	}
	return resp.Matches, out
}

// TestCodeMatchGoNewNodeParity pins the tree-sitter field spellings added
// for pure-Go parity: the same query must match the same count in cgo
// builds (real tree-sitter grammar) and CGO_ENABLED=0 builds (go/ast).
func TestCodeMatchGoNewNodeParity(t *testing.T) {
	if !codeMatchAvailable {
		t.Skip("CodeMatch unavailable in this build")
	}
	cases := []struct {
		name    string
		src     string
		pattern string
		want    int
	}{
		{
			name:    "import direct spec",
			src:     "package demo\n\nimport \"fmt\"\nimport alias \"os\"\n\nvar _ = fmt.Sprint\nvar _ = alias.Args\n",
			pattern: `(import_declaration (import_spec path: (interpreted_string_literal) @path) @spec) @decl`,
			want:    2,
		},
		{
			name:    "import grouped spec list",
			src:     "package demo\n\nimport (\n\t\"fmt\"\n)\n\nvar _ = fmt.Sprint\n",
			pattern: `(import_declaration (import_spec_list (import_spec path: (interpreted_string_literal) @path) @spec) @list) @decl`,
			want:    1,
		},
		{
			name:    "assignment statement",
			src:     "package demo\n\nfunc run() {\n\tx = compute()\n\ty := x + 1\n\t_ = y\n}\n",
			pattern: `(assignment_statement left: (expression_list (identifier) @left) right: (expression_list (call_expression function: (identifier) @callee) @call)) @stmt`,
			want:    1,
		},
		{
			name:    "short var declaration with binary",
			src:     "package demo\n\nfunc run() {\n\tx = compute()\n\ty := x + 1\n\t_ = y\n}\n",
			pattern: `(short_var_declaration left: (expression_list (identifier) @left) right: (expression_list (binary_expression left: (identifier) @l right: (int_literal) @r) @bin)) @stmt`,
			want:    1,
		},
		{
			name:    "var spec",
			src:     "package demo\n\nvar count int = 3\n\nconst Limit = 10\n",
			pattern: `(var_declaration (var_spec name: (identifier) @name type: (type_identifier) @typ value: (expression_list (int_literal) @val)) @spec) @decl`,
			want:    1,
		},
		{
			name:    "const spec",
			src:     "package demo\n\nvar count int = 3\n\nconst Limit = 10\n",
			pattern: `(const_declaration (const_spec name: (identifier) @name value: (expression_list (int_literal) @val)) @spec) @decl`,
			want:    1,
		},
		{
			name:    "composite literal keyed element",
			src:     "package demo\n\ntype Point struct{ X, Y int }\n\nfunc run() {\n\tp := Point{X: 1}\n\ts := []int{7}\n\t_, _ = p, s\n}\n",
			pattern: `(composite_literal type: (type_identifier) @typ body: (literal_value (keyed_element (literal_element (identifier) @key) (literal_element (int_literal) @val) @elem) @body)) @lit`,
			want:    1,
		},
		{
			name:    "composite literal element",
			src:     "package demo\n\ntype Point struct{ X, Y int }\n\nfunc run() {\n\tp := Point{X: 1}\n\ts := []int{7}\n\t_, _ = p, s\n}\n",
			pattern: `(composite_literal body: (literal_value (literal_element (int_literal) @val) @elem) @body) @lit`,
			want:    1,
		},
		{
			name:    "func literal",
			src:     "package demo\n\nfunc run() {\n\tf := func(a int) string { return \"x\" }\n\t_ = f\n}\n",
			pattern: `(func_literal parameters: (parameter_list (parameter_declaration name: (identifier) @param type: (type_identifier) @ptyp) @decl) @params result: (type_identifier) @res body: (block (return_statement (expression_list (interpreted_string_literal) @s) @ret) @body)) @lit`,
			want:    1,
		},
		{
			name:    "expression statement call",
			src:     "package demo\n\nfunc run() {\n\tf(1)\n\tdefer cleanup()\n}\n",
			pattern: `(expression_statement (call_expression function: (identifier) @callee) @call) @stmt`,
			want:    1,
		},
		{
			name:    "defer statement call",
			src:     "package demo\n\nfunc run() {\n\tf(1)\n\tdefer cleanup()\n\tgo worker()\n}\n",
			pattern: `(defer_statement (call_expression function: (identifier) @callee) @call) @stmt`,
			want:    1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeMatchTree(t, map[string]string{"demo.go": tc.src})
			matches, out := execCodeMatchShared(t, tc.pattern, root)
			if matches != tc.want {
				t.Fatalf("pattern %q matches = %d, want %d\n%s", tc.pattern, matches, tc.want, out)
			}
		})
	}
}

// TestCodeMatchGoControlFlowParity pins the control-flow spellings added
// for pure-Go parity (improve3 batch A): if/for/range/switch/select/
// type-switch patterns must match identically in cgo builds (bundled
// tree-sitter-go grammar) and CGO_ENABLED=0 builds (go/ast). Field and
// node names are the bundled grammar's, verified against its parse trees:
// expression_switch_statement/expression_case/type_case/default_case and
// range_clause/for_clause (there are no switch_statement, range_statement,
// case_clause or statement_list nodes in the bundled grammar), and case
// bodies/block contents are direct statement children. Patterns avoid
// captures over multi-element list fields where the two engines' match
// multiplicity differs by design (see the plan doc).
func TestCodeMatchGoControlFlowParity(t *testing.T) {
	if !codeMatchAvailable {
		t.Skip("CodeMatch unavailable in this build")
	}
	cases := []struct {
		name    string
		src     string
		pattern string
		want    int
	}{
		{
			name:    "if initializer condition consequence alternative",
			src:     "package demo\n\nfunc run() {\n\tif x := 1; x > 0 {\n\t\t_ = x\n\t} else {\n\t\t_ = 0\n\t}\n}\n",
			pattern: `(if_statement initializer: (short_var_declaration) @init condition: (binary_expression) @c consequence: (block) @cons alternative: (block) @alt) @i`,
			want:    1,
		},
		{
			name:    "else-if chain matches nested ifs",
			src:     "package demo\n\nfunc run() {\n\tif true {\n\t\t_ = 1\n\t} else if true {\n\t\t_ = 2\n\t} else {\n\t\t_ = 3\n\t}\n}\n",
			pattern: `(if_statement condition: (true) @c) @i`,
			want:    2,
		},
		{
			name:    "for clause initializer condition update body",
			src:     "package demo\n\nfunc run() {\n\tfor i := 0; i < 3; i++ {\n\t\t_ = i\n\t}\n}\n",
			pattern: `(for_statement (for_clause initializer: (short_var_declaration) @i condition: (binary_expression) @c update: (inc_statement (identifier) @n) @u) @cl body: (block) @b) @f`,
			want:    1,
		},
		{
			name:    "for bare condition child",
			src:     "package demo\n\nfunc run() {\n\ti := 0\n\tfor i < 3 {\n\t\t_ = i\n\t}\n\t_ = i\n}\n",
			pattern: `(for_statement (binary_expression) @c body: (block) @b) @f`,
			want:    1,
		},
		{
			name:    "for infinite body continue",
			src:     "package demo\n\nfunc run() {\n\tfor {\n\t\tcontinue\n\t}\n}\n",
			pattern: `(for_statement body: (block (continue_statement) @c) @b) @f`,
			want:    1,
		},
		{
			name:    "range single var left list",
			src:     "package demo\n\nvar xs []int\n\nfunc run() {\n\tfor v := range xs {\n\t\t_ = v\n\t}\n}\n",
			pattern: `(for_statement (range_clause left: (expression_list (identifier) @v) @l right: (identifier) @xs) @rc body: (block) @b) @f`,
			want:    1,
		},
		{
			name:    "range empty left",
			src:     "package demo\n\nvar xs []int\n\nfunc run() {\n\tfor range xs {\n\t\t_ = 1\n\t}\n}\n",
			pattern: `(range_clause right: (identifier) @x) @rc`,
			want:    1,
		},
		{
			name:    "expression switch initializer value case",
			src:     "package demo\n\nvar xs []int\n\nfunc run() {\n\tswitch n := len(xs); n {\n\tcase 1:\n\t\t_ = n\n\t}\n}\n",
			pattern: `(expression_switch_statement initializer: (short_var_declaration) @i value: (identifier) @v (expression_case value: (expression_list (int_literal) @x) @l) @c) @s`,
			want:    1,
		},
		{
			name:    "expression switch case and default bodies",
			src:     "package demo\n\nfunc run() int {\n\tswitch 9 {\n\tcase 9:\n\t\treturn 9\n\tdefault:\n\t\treturn 0\n\t}\n}\n",
			pattern: `(expression_switch_statement (expression_case value: (expression_list (int_literal) @v) @l (return_statement) @r) @c (default_case (return_statement) @dr) @d) @s`,
			want:    1,
		},
		{
			name:    "type switch alias value type case",
			src:     "package demo\n\nfunc run(v interface{}) {\n\tswitch t := v.(type) {\n\tcase int:\n\t\t_ = t\n\t}\n}\n",
			pattern: `(type_switch_statement alias: (expression_list (identifier) @a) @al value: (identifier) @v (type_case type: (type_identifier) @t) @c) @s`,
			want:    1,
		},
		{
			name:    "type switch initializer value no alias",
			src:     "package demo\n\nfunc run(v interface{}) {\n\tswitch i := 1; v.(type) {\n\tcase int:\n\t\t_ = v\n\t\t_ = i\n\t}\n}\n",
			pattern: `(type_switch_statement initializer: (short_var_declaration) @i value: (identifier) @v) @s`,
			want:    1,
		},
		{
			name:    "type case multiple types",
			src:     "package demo\n\nfunc run(v interface{}) {\n\tswitch v.(type) {\n\tcase string, bool:\n\t\t_ = v\n\t}\n}\n",
			pattern: `(type_case type: (type_identifier) @t) @c`,
			want:    1,
		},
		{
			name:    "select recv-assign send and default",
			src:     "package demo\n\nvar ch chan int\n\nfunc run() {\n\tselect {\n\tcase x := <-ch:\n\t\t_ = x\n\tcase ch <- 42:\n\tdefault:\n\t}\n}\n",
			pattern: `(select_statement (communication_case communication: (receive_statement left: (expression_list (identifier) @x) @l right: (unary_expression) @r) @comm) @cc (communication_case communication: (send_statement channel: (identifier) @ch value: (int_literal) @val) @send) @sc (default_case) @d) @s`,
			want:    1,
		},
		{
			name:    "select recv-only communication case",
			src:     "package demo\n\nvar ch chan int\n\nfunc run() {\n\tselect {\n\tcase <-ch:\n\tdefault:\n\t}\n}\n",
			pattern: `(communication_case communication: (receive_statement right: (unary_expression operand: (identifier) @ch) @r) @comm) @c`,
			want:    1,
		},
		{
			name:    "send statement plain",
			src:     "package demo\n\nvar ch chan int\n\nfunc run() {\n\tch <- 1\n}\n",
			pattern: `(send_statement channel: (identifier) @ch value: (int_literal) @v) @s`,
			want:    1,
		},
		{
			name:    "dec statement",
			src:     "package demo\n\nfunc run() {\n\ti := 0\n\ti--\n\t_ = i\n}\n",
			pattern: `(dec_statement (identifier) @i) @s`,
			want:    1,
		},
		{
			name:    "fallthrough in expression case",
			src:     "package demo\n\nfunc run() {\n\tswitch 1 {\n\tcase 1:\n\t\tfallthrough\n\tcase 2:\n\t}\n}\n",
			pattern: `(expression_case (fallthrough_statement) @f) @c`,
			want:    1,
		},
		{
			name:    "break in for body block",
			src:     "package demo\n\nfunc run() {\n\tfor {\n\t\tbreak\n\t}\n}\n",
			pattern: `(block (break_statement) @b) @blk`,
			want:    1,
		},
		{
			name:    "goto with unfielded label_name",
			src:     "package demo\n\nfunc run() {\n\tgoto done\n\t_ = 1\ndone:\n\t_ = 2\n}\n",
			pattern: `(goto_statement (label_name) @l) @g`,
			want:    1,
		},
		{
			name:    "labeled statement label field and statement child",
			src:     "package demo\n\nfunc run() {\ndone:\n\t_ = 2\n}\n",
			pattern: `(labeled_statement label: (label_name) @l (assignment_statement) @s) @ls`,
			want:    1,
		},
		{
			name:    "break with label_name",
			src:     "package demo\n\nfunc run() {\nouter:\n\tfor {\n\t\tbreak outer\n\t}\n}\n",
			pattern: `(break_statement (label_name) @l) @b`,
			want:    1,
		},
		{
			name:    "continue with label_name",
			src:     "package demo\n\nfunc run() {\nouter:\n\tfor {\n\t\tcontinue outer\n\t}\n}\n",
			pattern: `(continue_statement (label_name) @l) @c`,
			want:    1,
		},
		{
			name:    "labeled for with labeled break inside",
			src:     "package demo\n\nfunc run() {\nouter:\n\tfor {\n\t\tbreak outer\n\t}\n}\n",
			pattern: `(labeled_statement label: (label_name) @l (for_statement body: (block (break_statement (label_name) @bl) @bb) @f) @ls)`,
			want:    1,
		},
		{
			// Root label_name collects label positions only (labeled
			// statements + goto/break/continue labels), never every ident.
			name:    "root label_name collects label positions only",
			src:     "package demo\n\nfunc run() {\nouter:\n\tfor {\n\t\tbreak outer\n\t}\n\tgoto done\n\t_ = 1\ndone:\n\t_ = 2\n\tfor {\n\t\tcontinue done\n\t}\n}\n",
			pattern: `(label_name) @l`,
			want:    5,
		},
		{
			name:    "unfielded break without label does not match label_name child",
			src:     "package demo\n\nfunc run() {\n\tfor {\n\t\tbreak\n\t}\n}\n",
			pattern: `(break_statement (label_name) @l) @b`,
			want:    0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeMatchTree(t, map[string]string{"demo.go": tc.src})
			matches, out := execCodeMatchShared(t, tc.pattern, root)
			if matches != tc.want {
				t.Fatalf("pattern %q matches = %d, want %d\n%s", tc.pattern, matches, tc.want, out)
			}
		})
	}
}

func TestCodeMatchUnsupportedLanguage(t *testing.T) {
	tool := CodeMatchTool{}
	if _, err := tool.Execute(testCtx(), json.RawMessage(
		`{"pattern":"(x)","language":"ruby"}`,
	)); err == nil {
		t.Fatal("unsupported language must error")
	}
}
