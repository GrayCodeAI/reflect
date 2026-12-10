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
	"function_declaration":   true, // *ast.FuncDecl with no receiver
	"method_declaration":     true, // *ast.FuncDecl with a receiver
	"type_declaration":       true, // *ast.GenDecl (token.TYPE)
	"type_spec":              true, // *ast.TypeSpec
	"call_expression":        true, // *ast.CallExpr
	"selector_expression":    true, // *ast.SelectorExpr
	"struct_type":            true, // *ast.StructType
	"interface_type":         true, // *ast.InterfaceType
	"field_declaration":      true, // *ast.Field inside a struct/interface
	"field_declaration_list": true, // *ast.FieldList (struct/interface fields)
	"parameter_declaration":  true, // *ast.Field in a FuncType parameter list
	"parameter_list":         true, // *ast.FieldList (FuncType params)
	"identifier":             true, // *ast.Ident
	"type_identifier":        true, // *ast.Ident in a type position
	"field_identifier":       true, // *ast.Ident (selector field / struct field name)
	"string_literal":         true, // *ast.BasicLit (token.STRING)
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
	"expression_statement":          true, // python/typescript (Go tree-sitter differs)
}

// supportedGoQueryFields whitelists field: constraints per node type. A field
// not listed here is a compile-time error rather than a silent non-match:
// go/ast either has no such position, or this dialect does not expose it.
var supportedGoQueryFields = map[string]map[string]bool{
	"function_declaration":  {"name": true, "receiver": true, "parameters": true, "result": true},
	"method_declaration":    {"name": true, "receiver": true, "parameters": true, "result": true},
	"type_declaration":      {"name": true}, // tolerant shorthand for the single type_spec's name
	"type_spec":             {"name": true, "type": true},
	"call_expression":       {"function": true},
	"selector_expression":   {"operand": true, "field": true},
	"field_declaration":     {"name": true, "type": true},
	"parameter_declaration": {"name": true, "type": true},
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
		return fmt.Errorf("invalid pattern for go: unsupported node type %q in pure-Go structural search (supported: call_expression, field_declaration, function_declaration, interface_type, method_declaration, parameter_declaration, selector_expression, string_literal, struct_type, type_declaration, type_spec, and identifier/type_identifier/field_identifier; use a cgo build for the full tree-sitter Go grammar)", node.Type)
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
