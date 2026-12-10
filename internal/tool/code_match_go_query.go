//go:build !cgo

package tool

import (
	"fmt"
	"sort"
	"strings"
)

// This file implements the pure-Go (CGO_ENABLED=0) dialect of the CodeMatch
// query language. It deliberately accepts only the tree-sitter-style
// S-expression shapes that go/ast can answer honestly for Go source:
//
//	(function_declaration name: (identifier) @name) @fn
//	(method_declaration name: (identifier) @name) @method
//	(type_declaration (type_spec name: (type_identifier) @name) @spec) @decl
//	(call_expression function: (identifier) @callee) @call
//	(call_expression function: (selector_expression field: (field_identifier) @sel) @callee) @call
//	(import_declaration (import_spec path: (interpreted_string_literal) @path) @spec) @decl
//	(assignment_statement left: (expression_list (identifier) @left) right: (expression_list (call_expression) @call)) @stmt
//	(short_var_declaration left: (expression_list (identifier) @left) right: (expression_list (identifier) @right)) @stmt
//	(var_declaration (var_spec name: (identifier) @name value: (expression_list (int_literal) @val)) @spec) @decl
//	(const_declaration (const_spec name: (identifier) @name) @spec) @decl
//	(composite_literal type: (type_identifier) @typ body: (literal_value (keyed_element (literal_element (identifier) @key) (literal_element (int_literal) @val)) @elem) @body) @lit
//	(func_literal parameters: (parameter_list (parameter_declaration name: (identifier) @p)) @params) @lit
//	(binary_expression left: (identifier) @l right: (identifier) @r) @bin
//	(expression_statement (call_expression function: (identifier) @callee) @call) @stmt
//	(if_statement initializer: (short_var_declaration) @init condition: (binary_expression) @c consequence: (block) @cons alternative: (block) @alt) @if
//	(for_statement (for_clause initializer: (short_var_declaration) @i condition: (binary_expression) @c update: (inc_statement (identifier) @n) @u) @clause body: (block) @b) @for
//	(for_statement (range_clause left: (expression_list (identifier) @k) @l right: (identifier) @xs) @rc body: (block) @b) @for
//	(expression_switch_statement initializer: (short_var_declaration) @i value: (identifier) @v (expression_case value: (expression_list (int_literal) @x) @l) @c (default_case) @d) @sw
//	(type_switch_statement alias: (expression_list (identifier) @a) @al value: (identifier) @v (type_case type: (type_identifier) @t) @c) @sw
//	(select_statement (communication_case communication: (receive_statement left: (expression_list (identifier) @x) @l right: (unary_expression) @r) @comm) @cc (communication_case communication: (send_statement channel: (identifier) @ch value: (int_literal) @v) @s) @sc (default_case) @d) @sel
//	(goto_statement (label_name) @l) @g
//	(break_statement (label_name) @l) @b   (continue_statement likewise)
//	(labeled_statement label: (label_name) @l (assignment_statement) @s) @ls
//
// Field names follow the tree-sitter-go grammar as linked into cgo builds
// (the bundled smacker/go-tree-sitter golang grammar, verified empirically
// against its parse trees — not the newer v0.25 node-types.json, which
// diverges on statement_list case bodies; see
// docs/plans/top20-improve3-batch-a.md), including the list-node shapes:
// assignments and spec values carry expression_list fields in tree-sitter,
// so the canonical spellings above use (expression_list ...). The pure-Go
// matcher also accepts the individual elements directly under those fields
// (e.g. left: (identifier) @x) as a convenience; the tree-sitter spelling
// is the one that behaves identically in cgo builds. The same convenience
// applies to for_statement: the grammar carries initializer/condition/
// update on the for_clause child (there are no init/post fields anywhere
// in the grammar), but this dialect also resolves them flattened onto
// (for_statement ...) reaching the same go/ast Init/Cond/Post slots; cgo
// builds reject those field spellings at compile time. Control-flow node
// names are the bundled grammar's: expression_switch_statement (not
// switch_statement), expression_case/type_case/default_case (not
// case_clause), range_clause under for_statement (not range_statement),
// and case bodies are direct statement children (no statement_list node).
// Label shapes likewise follow the bundled grammar, verified empirically
// against its parse trees and query compilation (improve5 batch D):
// goto/break/continue carry an unfielded label_name child (the grammar
// has no label field on them — label: fails cgo compilation), while
// labeled_statement has a label field but an unfielded statement child
// (statement: fails cgo compilation). This dialect mirrors that exactly
// instead of accepting spellings only one build would honor.
//
// Anything outside the supported node/field tables below is a compile-time
// error (before any file is walked), never a silent empty result. Constructs
// tree-sitter offers but this dialect does not — alternation [...],
// quantifiers ?/*/+ , anchors, #eq? predicates, quoted anonymous tokens —
// are likewise rejected with the offending character/construct named.
//
// go/ast has a single *ast.Ident type, so identifier / type_identifier /
// field_identifier are interchangeable as a *kind* check; the node's
// position (function name, type name, selector field, ...) is enforced by
// the field resolution in code_match_nocgo.go, which is where the semantics
// actually live.

type queryNode struct {
	Type     string
	Captures []string
	Fields   []queryField
	Children []*queryNode
}

type queryField struct {
	Name string
	Node *queryNode
}

type queryTokenKind int

const (
	tokLParen queryTokenKind = iota
	tokRParen
	tokColon
	tokIdent
	tokCapture
	tokEOF
)

type queryToken struct {
	kind queryTokenKind
	text string
	pos  int
}

func lexQuery(pattern string) ([]queryToken, error) {
	var toks []queryToken
	for i := 0; i < len(pattern); {
		c := pattern[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '(':
			toks = append(toks, queryToken{kind: tokLParen, text: "(", pos: i})
			i++
		case c == ')':
			toks = append(toks, queryToken{kind: tokRParen, text: ")", pos: i})
			i++
		case c == ':':
			toks = append(toks, queryToken{kind: tokColon, text: ":", pos: i})
			i++
		case c == '@':
			start := i
			j := i + 1
			for j < len(pattern) && isCaptureChar(pattern[j]) {
				j++
			}
			name := pattern[i+1 : j]
			if name == "" || !(isLetter(pattern[i+1]) || pattern[i+1] == '_') {
				return nil, fmt.Errorf("invalid pattern for go: empty or invalid capture at offset %d", start)
			}
			toks = append(toks, queryToken{kind: tokCapture, text: name, pos: start})
			i = j
		case isLetter(c) || c == '_':
			j := i
			for j < len(pattern) && (isLetter(pattern[j]) || isDigit(pattern[j]) || pattern[j] == '_') {
				j++
			}
			toks = append(toks, queryToken{kind: tokIdent, text: pattern[i:j], pos: i})
			i = j
		default:
			return nil, fmt.Errorf("invalid pattern for go: unsupported character %q at offset %d (alternation, quantifiers, anchors, predicates and quoted tokens are not supported by the pure-Go Go query dialect)", string(c), i)
		}
	}
	toks = append(toks, queryToken{kind: tokEOF, pos: len(pattern)})
	return toks, nil
}

func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isCaptureChar(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '_' || c == '.' || c == '-'
}

type queryParser struct {
	toks []queryToken
	pos  int
}

func (p *queryParser) peek() queryToken { return p.toks[p.pos] }

func (p *queryParser) next() queryToken {
	t := p.toks[p.pos]
	if p.pos < len(p.toks)-1 {
		p.pos++
	}
	return t
}

func parseQuery(pattern string) ([]*queryNode, error) {
	toks, err := lexQuery(pattern)
	if err != nil {
		return nil, err
	}
	p := &queryParser{toks: toks}
	var roots []*queryNode
	for p.peek().kind != tokEOF {
		node, err := p.parseNode()
		if err != nil {
			return nil, err
		}
		roots = append(roots, node)
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("invalid pattern for go: empty pattern")
	}
	return roots, nil
}

func (p *queryParser) parseNode() (*queryNode, error) {
	open := p.next()
	if open.kind != tokLParen {
		return nil, fmt.Errorf("invalid pattern for go: expected '(' at offset %d, got %q", open.pos, describeQueryToken(open))
	}
	typeTok := p.next()
	if typeTok.kind != tokIdent {
		return nil, fmt.Errorf("invalid pattern for go: expected node type after '(' at offset %d, got %q", typeTok.pos, describeQueryToken(typeTok))
	}
	node := &queryNode{Type: typeTok.text}
	for {
		t := p.peek()
		switch t.kind {
		case tokRParen:
			p.next()
			for p.peek().kind == tokCapture {
				node.Captures = append(node.Captures, p.next().text)
			}
			return node, nil
		case tokEOF:
			return nil, fmt.Errorf("invalid pattern for go: unterminated (%s pattern", node.Type)
		case tokCapture:
			// Tolerated (identifier @name) spelling; canonical is (identifier) @name.
			node.Captures = append(node.Captures, p.next().text)
		case tokIdent:
			fieldTok := p.next()
			if p.peek().kind != tokColon {
				return nil, fmt.Errorf("invalid pattern for go: unexpected bare identifier %q inside (%s ...) at offset %d (quoted anonymous tokens are not supported in the pure-Go Go dialect)", fieldTok.text, node.Type, fieldTok.pos)
			}
			p.next() // consume ':'
			child, err := p.parseNode()
			if err != nil {
				return nil, err
			}
			node.Fields = append(node.Fields, queryField{Name: fieldTok.text, Node: child})
		case tokLParen:
			child, err := p.parseNode()
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, child)
		default:
			return nil, fmt.Errorf("invalid pattern for go: unexpected %q inside (%s ...) at offset %d", describeQueryToken(t), node.Type, t.pos)
		}
	}
}

func describeQueryToken(t queryToken) string {
	switch t.kind {
	case tokEOF:
		return "end of pattern"
	case tokCapture:
		return "@" + t.text
	default:
		return t.text
	}
}

// supportedGoQueryNodes is the pure-Go dialect's node-type whitelist. Every
// entry maps to exactly one go/ast node kind (see nodeKindMatches).
var supportedGoQueryNodes = map[string]bool{
	"function_declaration":        true, // *ast.FuncDecl with no receiver
	"method_declaration":          true, // *ast.FuncDecl with a receiver
	"type_declaration":            true, // *ast.GenDecl (token.TYPE)
	"type_spec":                   true, // *ast.TypeSpec
	"import_declaration":          true, // *ast.GenDecl (token.IMPORT)
	"import_spec":                 true, // *ast.ImportSpec
	"import_spec_list":            true, // synthetic list over a grouped import declaration's specs
	"var_declaration":             true, // *ast.GenDecl (token.VAR)
	"const_declaration":           true, // *ast.GenDecl (token.CONST)
	"var_spec":                    true, // *ast.ValueSpec whose parent declaration is VAR (not value_spec — no such tree-sitter-go node)
	"var_spec_list":               true, // synthetic list over a grouped var declaration's specs
	"const_spec":                  true, // *ast.ValueSpec whose parent declaration is CONST
	"assignment_statement":        true, // *ast.AssignStmt with operator other than :=
	"short_var_declaration":       true, // *ast.AssignStmt with :=
	"composite_literal":           true, // *ast.CompositeLit
	"literal_value":               true, // synthetic list over a composite literal's elements
	"literal_element":             true, // synthetic wrapper over one non-keyed composite element
	"keyed_element":               true, // *ast.KeyValueExpr inside a composite literal
	"func_literal":                true, // *ast.FuncLit
	"expression_list":             true, // synthetic list over an assignment/spec/return expression slice
	"argument_list":               true, // synthetic list over a call's arguments
	"expression_statement":        true, // *ast.ExprStmt
	"binary_expression":           true, // *ast.BinaryExpr
	"unary_expression":            true, // *ast.UnaryExpr
	"index_expression":            true, // *ast.IndexExpr / *ast.IndexListExpr
	"slice_expression":            true, // *ast.SliceExpr
	"type_assertion_expression":   true, // *ast.TypeAssertExpr
	"parenthesized_expression":    true, // *ast.ParenExpr
	"return_statement":            true, // *ast.ReturnStmt
	"defer_statement":             true, // *ast.DeferStmt
	"go_statement":                true, // *ast.GoStmt
	"if_statement":                true, // *ast.IfStmt
	"for_statement":               true, // *ast.ForStmt, or *ast.RangeStmt (range form)
	"for_clause":                  true, // synthetic clause node over a clause-form *ast.ForStmt (Init/Post present)
	"range_clause":                true, // synthetic clause node over a *ast.RangeStmt
	"expression_switch_statement": true, // *ast.SwitchStmt (bundled grammar has no switch_statement node)
	"expression_case":             true, // *ast.CaseClause with a value list, under expression_switch_statement
	"type_switch_statement":       true, // *ast.TypeSwitchStmt
	"type_case":                   true, // *ast.CaseClause with a type list, under type_switch_statement
	"default_case":                true, // *ast.CaseClause with nil List, or *ast.CommClause with nil Comm
	"select_statement":            true, // *ast.SelectStmt
	"communication_case":          true, // *ast.CommClause with a communication statement
	"send_statement":              true, // *ast.SendStmt
	"receive_statement":           true, // synthetic wrapper over a select receive (AssignStmt/ExprStmt of a <- unary)
	"inc_statement":               true, // *ast.IncDecStmt token.INC
	"dec_statement":               true, // *ast.IncDecStmt token.DEC
	"break_statement":             true, // *ast.BranchStmt token.BREAK
	"continue_statement":          true, // *ast.BranchStmt token.CONTINUE
	"fallthrough_statement":       true, // *ast.BranchStmt token.FALLTHROUGH
	"goto_statement":              true, // *ast.BranchStmt token.GOTO
	"labeled_statement":           true, // *ast.LabeledStmt
	"block":                       true, // *ast.BlockStmt
	"call_expression":             true, // *ast.CallExpr
	"selector_expression":         true, // *ast.SelectorExpr
	"struct_type":                 true, // *ast.StructType
	"interface_type":              true, // *ast.InterfaceType
	"field_declaration":           true, // *ast.Field inside a struct/interface
	"field_declaration_list":      true, // *ast.FieldList (struct/interface fields)
	"parameter_declaration":       true, // *ast.Field in a FuncType parameter list
	"parameter_list":              true, // *ast.FieldList (FuncType params)
	"identifier":                  true, // *ast.Ident
	"type_identifier":             true, // *ast.Ident in a type position
	"field_identifier":            true, // *ast.Ident (selector field / struct field name)
	"label_name":                  true, // *ast.Ident in a label position (labeled_statement / goto / break / continue)
	"string_literal":              true, // *ast.BasicLit (token.STRING); legacy alias for either string form
	"interpreted_string_literal":  true, // *ast.BasicLit (token.STRING with "..." quotes)
	"raw_string_literal":          true, // *ast.BasicLit (token.STRING with backquotes)
	"int_literal":                 true, // *ast.BasicLit (token.INT)
	"float_literal":               true, // *ast.BasicLit (token.FLOAT)
	"rune_literal":                true, // *ast.BasicLit (token.CHAR)
	"true":                        true, // *ast.Ident named true
	"false":                       true, // *ast.Ident named false
	"nil":                         true, // *ast.Ident named nil
	"iota":                        true, // *ast.Ident named iota
}

// knownNonGoQueryNodes are node types from the python/typescript grammars the
// cgo build links. Seeing one in a pure-Go build means the caller is asking
// for a language this build cannot search — an honest requires-cgo error,
// not "no matches".
var knownNonGoQueryNodes = map[string]bool{
	"function_definition":           true, // python
	"decorated_definition":          true, // python
	"class_definition":              true, // python
	"generator_function_definition": true, // python
	"async_function_definition":     true, // python (spelling varies; harmless if absent)
	"call":                          true, // python call node
	"arrow_function":                true, // typescript/tsx
	"function_expression":           true, // typescript/tsx (also python lambda-ish)
	"method_definition":             true, // typescript/tsx
	"interface_declaration":         true, // typescript/tsx
	"type_alias_declaration":        true, // typescript/tsx
	"enum_declaration":              true, // typescript/tsx
	"class_declaration":             true, // typescript/tsx
	"abstract_class_declaration":    true, // typescript/tsx
	"lexical_declaration":           true, // typescript/tsx
	"variable_declarator":           true, // typescript/tsx
	"public_field_definition":       true, // typescript/tsx
	"subscript_expression":          true, // python/typescript
	// NOTE: expression_statement is NOT here — it is a supported Go node in
	// this dialect (*ast.ExprStmt); non-Go languages are rejected before
	// compilation, so a python/ts expression_statement pattern never
	// reaches Go matching.
}

// supportedGoQueryFields whitelists field: constraints per node type. A field
// not listed here is a compile-time error rather than a silent non-match:
// go/ast either has no such position, or this dialect does not expose it.
// Field names are the bundled tree-sitter-go grammar's (verified against
// the vendored node-types.json and, for control-flow nodes, empirically
// against the bundled grammar's parse trees). Anonymous-token fields
// exist in the grammar
// (assignment/binary `operator`) but are deliberately absent here: this
// dialect rejects quoted/anonymous tokens, so `operator:` is an honest
// compile-time error naming the supported fields, never a silent non-match.
var supportedGoQueryFields = map[string]map[string]bool{
	"function_declaration":      {"name": true, "receiver": true, "parameters": true, "result": true, "body": true},
	"method_declaration":        {"name": true, "receiver": true, "parameters": true, "result": true, "body": true},
	"type_declaration":          {"name": true}, // tolerant shorthand for the single type_spec's name
	"type_spec":                 {"name": true, "type": true},
	"import_spec":               {"name": true, "path": true},
	"var_spec":                  {"name": true, "type": true, "value": true},
	"const_spec":                {"name": true, "type": true, "value": true},
	"assignment_statement":      {"left": true, "right": true},
	"short_var_declaration":     {"left": true, "right": true},
	"composite_literal":         {"type": true, "body": true},
	"keyed_element":             {"key": true, "value": true},
	"func_literal":              {"parameters": true, "result": true, "body": true},
	"binary_expression":         {"left": true, "right": true},
	"unary_expression":          {"operand": true},
	"index_expression":          {"operand": true, "index": true},
	"slice_expression":          {"operand": true, "start": true, "end": true, "capacity": true},
	"type_assertion_expression": {"operand": true, "type": true},
	"call_expression":           {"function": true, "arguments": true},
	"selector_expression":       {"operand": true, "field": true},
	"field_declaration":         {"name": true, "type": true},
	"parameter_declaration":     {"name": true, "type": true},
	"if_statement":              {"initializer": true, "condition": true, "consequence": true, "alternative": true},
	// Grammar puts initializer/condition/update on the for_clause child;
	// the flattened spellings on for_statement are a documented pure-Go
	// convenience (cgo rejects them), like keyed_element key:/value:.
	"for_statement":               {"body": true, "initializer": true, "condition": true, "update": true},
	"for_clause":                  {"initializer": true, "condition": true, "update": true},
	"range_clause":                {"left": true, "right": true},
	"expression_switch_statement": {"initializer": true, "value": true},
	"expression_case":             {"value": true},
	"type_switch_statement":       {"initializer": true, "alias": true, "value": true},
	"type_case":                   {"type": true},
	"communication_case":          {"communication": true},
	"send_statement":              {"channel": true, "value": true},
	"receive_statement":           {"left": true, "right": true},
	// Bundled grammar: labeled_statement has a label field; its statement
	// child is unfielded. goto/break/continue have no fields at all (their
	// label_name child is unfielded) — deliberately absent here so those
	// spellings error honestly, exactly as cgo compilation rejects them.
	"labeled_statement": {"label": true},
}

// compileGoQuery parses and validates pattern for the pure-Go Go dialect.
// language is "" (auto-detect, Go only here) or "go"; non-Go languages are
// rejected by runCodeMatch before this is called. Validation happens before
// any file is walked, mirroring the cgo path's compile-before-walk contract.
func compileGoQuery(pattern, language string) ([]*queryNode, error) {
	roots, err := parseQuery(pattern)
	if err != nil {
		return nil, err
	}
	for _, root := range roots {
		if err := validateGoQueryNode(root, language); err != nil {
			return nil, err
		}
	}
	return roots, nil
}

func validateGoQueryNode(node *queryNode, language string) error {
	if knownNonGoQueryNodes[node.Type] {
		if language == "" {
			return fmt.Errorf("pattern node (%s): %s", node.Type, codeMatchMissing)
		}
		return fmt.Errorf("invalid pattern for go: node type %q is not a Go node (python/typescript/tsx patterns require a cgo build)", node.Type)
	}
	if !supportedGoQueryNodes[node.Type] {
		return fmt.Errorf("invalid pattern for go: unsupported node type %q in pure-Go structural search (supported: assignment_statement, binary_expression, block, break_statement, call_expression, communication_case, composite_literal, const_declaration, const_spec, continue_statement, dec_statement, default_case, defer_statement, expression_case, expression_list, expression_statement, expression_switch_statement, fallthrough_statement, field_declaration, for_clause, for_statement, func_literal, function_declaration, go_statement, goto_statement, if_statement, import_declaration, import_spec, inc_statement, index_expression, interface_type, labeled_statement, label_name, method_declaration, parameter_declaration, parenthesized_expression, range_clause, receive_statement, return_statement, select_statement, selector_expression, send_statement, short_var_declaration, slice_expression, string_literal/interpreted_string_literal/raw_string_literal, struct_type, type_assertion_expression, type_case, type_declaration, type_spec, type_switch_statement, unary_expression, var_declaration, var_spec, and identifier/type_identifier/field_identifier plus the literal/list helper types; note the bundled tree-sitter-go grammar names the switch forms expression_switch_statement/expression_case/type_case/default_case and the range form range_clause under for_statement (there are no switch_statement/range_statement/case_clause/statement_list nodes), and calls spec targets var_spec/const_spec (there is no value_spec node; goto/break/continue labels are unfielded label_name children and labeled_statement's statement child is unfielded — the bundled grammar has no label field on goto_statement/break_statement/continue_statement and no statement field on labeled_statement); use a cgo build for the full tree-sitter Go grammar)", node.Type)
	}
	allowed := supportedGoQueryFields[node.Type]
	for _, field := range node.Fields {
		if !allowed[field.Name] {
			return fmt.Errorf("invalid pattern for go: unsupported field %q on (%s) in pure-Go structural search (supported fields: %s)", field.Name, node.Type, strings.Join(sortedFieldNames(allowed), ", "))
		}
		if err := validateGoQueryNode(field.Node, language); err != nil {
			return err
		}
	}
	for _, child := range node.Children {
		if err := validateGoQueryNode(child, language); err != nil {
			return err
		}
	}
	return nil
}

func sortedFieldNames(m map[string]bool) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	// Deterministic output for error strings.
	sort.Strings(names)
	if len(names) == 0 {
		return []string{"(none)"}
	}
	return names
}
