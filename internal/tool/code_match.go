package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CodeMatchTool performs structural, AST-level code search using tree-sitter
// -style query patterns — the reflect counterpart to cocoindex-code's
// by-example structural grep. Patterns are query S-expressions, e.g. for Go:
//
//	(function_declaration name: (identifier) @name) @fn
//
// In cgo builds the patterns run over tree-sitter grammars for Go, Python,
// TypeScript and TSX (code_match_cgo.go). In pure-Go (CGO_ENABLED=0) release
// builds a documented subset of the same query shape runs over go/ast for
// Go files only (code_match_nocgo.go, code_match_go_query.go); other
// languages return a requires-cgo error instead of a silent empty result.
//
// Captures (@name) surface per match so callers extract identifiers without
// regex fragility. Unlike Grep (textual), matches are syntax-aware: comments
// and strings cannot produce false positives.
type CodeMatchTool struct{}

// CodeMatchInput is the typed input for CodeMatchTool.
type CodeMatchInput struct {
	Pattern  string `json:"pattern"`
	Path     string `json:"path"`
	Language string `json:"language"`
	Limit    int    `json:"limit"`
}

func (CodeMatchTool) Name() string      { return "CodeMatch" }
func (CodeMatchTool) RiskLevel() string { return "low" }
func (CodeMatchTool) Aliases() []string { return []string{"code_match", "match_code"} }

func (CodeMatchTool) Description() string {
	if !CodeMatchAvailable() {
		return "Unavailable in this build: " + codeMatchMissing + ". Use Grep or CodeSearch for textual/structural search instead; run `reflect doctor` for backend status."
	}
	return `Structural code search with tree-sitter-style query patterns. Matches the AST, not text: comments/strings cannot false-positive. Pattern is a query S-expression; use @captures to extract parts. Examples - Go functions: "(function_declaration name: (identifier) @name) @fn" | Go calls of one function: "(call_expression function: (identifier) @callee) @call" | Go imports: "(import_declaration (import_spec path: (interpreted_string_literal) @path) @spec) @decl" | Go assignments: "(assignment_statement left: (expression_list (identifier) @left) right: (expression_list (call_expression) @c)) @stmt" | Go var/const specs: "(var_declaration (var_spec name: (identifier) @name value: (expression_list (int_literal) @v)) @spec) @decl" (const_spec likewise; there is no value_spec node) | Go composite literals: "(composite_literal type: (type_identifier) @t body: (literal_value (keyed_element (literal_element (identifier) @k) (literal_element (int_literal) @v))) @body) @lit" | Go func literals: "(func_literal parameters: (parameter_list (parameter_declaration name: (identifier) @p)) @params) @lit" | Go if: "(if_statement initializer: (short_var_declaration) @i condition: (binary_expression) @c consequence: (block) @b) @if" | Go for: "(for_statement (for_clause initializer: (short_var_declaration) @i condition: (binary_expression) @c update: (inc_statement (identifier) @n) @u) @cl body: (block) @b) @for" | Go range: "(for_statement (range_clause left: (expression_list (identifier) @k) @l right: (identifier) @xs) @rc body: (block) @b) @for" | Go switch: "(expression_switch_statement value: (identifier) @v (expression_case value: (expression_list (int_literal) @x) @l) @c (default_case) @d) @sw" (there is no switch_statement/case_clause node) | Go type switch: "(type_switch_statement alias: (expression_list (identifier) @a) @al value: (identifier) @v (type_case type: (type_identifier) @t) @c) @sw" | Go select: "(select_statement (communication_case communication: (receive_statement right: (unary_expression) @r) @comm) @cc (default_case) @d) @sel" | Go goto/labels: "(goto_statement (label_name) @l) @g" | Go labeled statements: "(labeled_statement label: (label_name) @l (assignment_statement) @s) @ls" (goto/break/continue labels are unfielded label_name children in the bundled grammar — no label field; labeled_statement's statement child is likewise unfielded) | Python defs (cgo builds): "(function_definition name: (identifier) @name) @fn". cgo builds search go/python/typescript/tsx grammars; pure-Go CGO_ENABLED=0 builds search Go files only via go/ast (function/method/type/call/import/var/const/assignment/short-var/composite-literal/func-literal/binary/expression-statement/index/slice/type-assertion/return/defer/go/if/for/for_clause/range_clause/expression_switch_statement/expression_case/type_switch_statement/type_case/select_statement/communication_case/send_statement/receive_statement/inc/dec/break/continue/fallthrough/goto/labeled_statement/label_name patterns, with bundled tree-sitter-go field names) and return a requires-cgo error for other languages. Language auto-detects per file; restrict with language=go|python|typescript|tsx.`
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (CodeMatchTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"pattern":  {Type: "string", Description: "Tree-sitter-style query pattern (S-expression). Captures (@name) are returned per match. Pure-Go builds support a documented Go subset with bundled tree-sitter-go field names (function_declaration, method_declaration, type_declaration/type_spec, import_declaration/import_spec, var_declaration/var_spec, const_declaration/const_spec, assignment_statement, short_var_declaration, composite_literal/literal_value/keyed_element, func_literal, call_expression, selector_expression, binary_expression, unary_expression, index_expression, slice_expression, type_assertion_expression, expression_statement, if_statement (initializer/condition/consequence/alternative), for_statement/for_clause (initializer/condition/update; body on for_statement) and range_clause (left/right), expression_switch_statement (initializer/value) with expression_case (value)/default_case, type_switch_statement (initializer/alias/value) with type_case (type), select_statement with communication_case (communication), send_statement (channel/value), receive_statement (left/right), inc/dec/break/continue/fallthrough/goto statements (break/continue/goto labels are unfielded label_name children; the bundled grammar has no label field on them), labeled_statement (label field; statement child unfielded), label_name, return/defer/go statements, struct_type/interface_type, block, and the literal/list helper types; assignment/spec list fields use expression_list in the tree-sitter spelling; the bundled grammar has no switch_statement/range_statement/case_clause/statement_list nodes (use expression_switch_statement/expression_case/range_clause) and no init/post fields (use initializer/update); unsupported nodes/fields (including value_spec, switch_statement, and anonymous-token operator fields) error instead of silently returning nothing."},
			"path":     {Type: "string", Description: "Project directory (default: session working directory)."},
			"language": {Type: "string", Enum: []interface{}{"go", "python", "typescript", "tsx"}, Description: "Restrict to one language (default: all supported by this build; pure-Go CGO_ENABLED=0 builds support go only and error for python/typescript/tsx)."},
			"limit":    {Type: "integer", Minimum: 1, Maximum: 200, Description: "Maximum matches total (default 30)."},
		},
		Required: []string{"pattern"},
	}
}

func (CodeMatchTool) Parameters() map[string]interface{} {
	return codeMatchSchema.ToJSONSchema()
}

// codeMatchSchema is the single source of truth for CodeMatch's input schema.
var codeMatchSchema = CodeMatchTool{}.Schema()

// codeMatchHit is one structural match.
type codeMatchHit struct {
	File      string   `json:"file"`
	StartLine int      `json:"start_line"`
	EndLine   int      `json:"end_line"`
	Captures  []string `json:"captures,omitempty"`
	Snippet   string   `json:"snippet"`
}

// codeMatchLanguages maps file extensions to supported grammar names.
var codeMatchExtLang = map[string]string{
	".go": "go", ".py": "python",
	".ts": "typescript", ".tsx": "tsx", ".mts": "typescript", ".cts": "typescript",
}

func (CodeMatchTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	params, err := DecodeInput[CodeMatchInput]("CodeMatch", input)
	if err != nil {
		return "", err
	}
	params.Pattern = strings.TrimSpace(params.Pattern)
	if params.Pattern == "" {
		return "", fmt.Errorf("pattern is required")
	}
	params.Language = strings.ToLower(strings.TrimSpace(params.Language))

	root := params.Path
	if root == "" {
		if tc := GetToolContext(ctx); tc != nil && tc.WorkingDir != "" {
			root = tc.WorkingDir
		} else {
			var err error
			root, err = os.Getwd()
			if err != nil {
				return "", fmt.Errorf("resolve working directory: %w", err)
			}
		}
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve project path: %w", err)
	}
	if err := validatePathAllowed(ctx, absRoot); err != nil {
		return "", err
	}
	if params.Limit <= 0 {
		params.Limit = 30
	}
	if params.Limit > 200 {
		params.Limit = 200
	}

	return runCodeMatch(ctx, absRoot, params.Pattern, params.Language, params.Limit)
}
