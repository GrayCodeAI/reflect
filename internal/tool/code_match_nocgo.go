//go:build !cgo

package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Pure-Go CodeMatch engine (CGO_ENABLED=0 release builds).
//
// The cgo build (code_match_cgo.go) links tree-sitter grammars and is
// untouched. This build instead answers the same CodeMatch query shape —
// tree-sitter-style S-expressions with @captures, same JSON payload, same
// walk/skip rules, same snippet and ordering contract — for Go files only,
// using go/parser + go/ast, which are part of the standard library and need
// no cgo. The supported pattern dialect is documented in
// code_match_go_query.go; anything outside it errors at compile time.
//
// Non-Go languages (python/typescript/tsx) have no grammar here, so they
// return the honest requires-cgo error (codeMatchMissing) rather than a
// silent empty result or a textual approximation pretending to be
// structural. Use Grep/CodeSearch for those files, or a cgo build.

// CodeMatchAvailable reports whether structural CodeMatch is available in
// this binary. Pure-Go builds support Go files via go/ast, so the tool is
// available (and admitted to the default catalog) for Go queries; the full
// multi-language tree-sitter grammars remain cgo-only.
func CodeMatchAvailable() bool { return true }

// matchEngine is stateless: go/parser needs no per-language parser pool.
type matchEngine struct{}

func newMatchEngine() *matchEngine { return &matchEngine{} }

type captureInstance struct {
	name string
	node ast.Node
}

// syntheticListNode stands in for a tree-sitter node go/ast does not have
// as a node type: expression_list / argument_list (flat []ast.Expr
// slices), literal_value / literal_element (composite literal elements),
// import_spec_list / var_spec_list (grouped declaration specs), and the
// control-flow wrappers for_clause / range_clause / receive_statement
// (sub-spans of a *ast.ForStmt / *ast.RangeStmt / select receive, kept in
// src for field resolution). It carries the span of the underlying tokens
// so capture/snippet positions behave like the real node. It must never
// be handed to ast.Inspect / ast.Walk (unknown node types panic there);
// childCandidates handles synthetic parents explicitly before the
// descendant fallback.
type syntheticListNode struct {
	kind  string
	pos   token.Pos
	end   token.Pos
	elems []ast.Node
	src   ast.Node // clause/receive source statement for field resolution; nil for plain lists
}

func (n *syntheticListNode) Pos() token.Pos { return n.pos }
func (n *syntheticListNode) End() token.Pos { return n.end }

func exprListNode(kind string, exprs []ast.Expr) *syntheticListNode {
	if len(exprs) == 0 {
		return nil
	}
	elems := make([]ast.Node, 0, len(exprs))
	for _, e := range exprs {
		elems = append(elems, e)
	}
	return &syntheticListNode{kind: kind, pos: exprs[0].Pos(), end: exprs[len(exprs)-1].End(), elems: elems}
}

// exprFieldTargets are the field targets for a tree-sitter list-valued
// field backed by a []ast.Expr in go/ast: the synthetic list node first
// (the tree-sitter spelling, e.g. left: (expression_list ...)), then each
// element (the direct spelling, e.g. left: (identifier) @x). The matcher
// tries targets in order and keeps the first that matches.
func exprFieldTargets(kind string, exprs []ast.Expr) []ast.Node {
	if len(exprs) == 0 {
		return nil
	}
	out := []ast.Node{exprListNode(kind, exprs)}
	for _, e := range exprs {
		out = append(out, e)
	}
	return out
}

func literalValueNode(lit *ast.CompositeLit) *syntheticListNode {
	elems := make([]ast.Node, 0, len(lit.Elts))
	for _, e := range lit.Elts {
		elems = append(elems, e)
	}
	return &syntheticListNode{kind: "literal_value", pos: lit.Lbrace, end: lit.Rbrace + 1, elems: elems}
}

func literalElementNode(expr ast.Expr) *syntheticListNode {
	return &syntheticListNode{kind: "literal_element", pos: expr.Pos(), end: expr.End(), elems: []ast.Node{expr}}
}

func specListNode(kind string, specs []ast.Spec, pos, end token.Pos) *syntheticListNode {
	elems := make([]ast.Node, 0, len(specs))
	for _, s := range specs {
		elems = append(elems, s)
	}
	return &syntheticListNode{kind: kind, pos: pos, end: end, elems: elems}
}

// --- control-flow helpers (improve3 batch A) ---
//
// Bundled-grammar shapes (verified empirically against parse trees):
// if_statement carries initializer/condition/consequence/alternative;
// for_statement carries a for_clause or range_clause child plus body
// (a bare condition is an unfielded child); expression_switch_statement
// carries initializer/value plus expression_case/default_case children;
// type_switch_statement carries initializer/alias/value plus
// type_case/default_case children; select_statement carries
// communication_case/default_case children directly (no body block).
// go/ast flattens these differently (ForStmt Init/Cond/Post, RangeStmt,
// SwitchStmt Body of CaseClauses, CommClause), hence the wrappers below.

// forClauseForm reports whether fs uses the semicolon clause form
// (init and/or post present) as opposed to the bare-condition or
// infinite form. go/ast cannot distinguish `for ;cond; {}` (empty init/
// post) from `for cond {}` — both have nil Init/Post — so the empty
// clause form is treated as bare-condition here (one known divergence:
// a for_clause pattern misses `for ;cond; {}` in pure-Go builds).
func forClauseForm(fs *ast.ForStmt) bool { return fs.Init != nil || fs.Post != nil }

// forClauseNode wraps a clause-form ForStmt as a for_clause synthetic
// spanning only the clause (init;cond;post), with the present parts as
// unfielded-child elements in source order.
func forClauseNode(fs *ast.ForStmt) *syntheticListNode {
	var elems []ast.Node
	var pos, end token.Pos
	add := func(n ast.Node) {
		if n == nil {
			return
		}
		if !pos.IsValid() {
			pos = n.Pos()
		}
		end = n.End()
		elems = append(elems, n)
	}
	add(fs.Init)
	add(fs.Cond)
	add(fs.Post)
	return &syntheticListNode{kind: "for_clause", pos: pos, end: end, elems: elems, src: fs}
}

// rangeLeftExprs is the non-nil key/value expressions of a range clause
// (the grammar's left expression_list; empty for `for range xs`).
func rangeLeftExprs(rs *ast.RangeStmt) []ast.Expr {
	var out []ast.Expr
	if rs.Key != nil {
		out = append(out, rs.Key)
	}
	if rs.Value != nil {
		out = append(out, rs.Value)
	}
	return out
}

// rangeClauseNode wraps a RangeStmt as a range_clause synthetic spanning
// "left := range expr" (without the body block). Elements are the left
// expression_list (when present) and the right expression.
func rangeClauseNode(rs *ast.RangeStmt) *syntheticListNode {
	pos := rs.X.Pos()
	if rs.Key != nil {
		pos = rs.Key.Pos()
	} else if rs.Value != nil {
		pos = rs.Value.Pos()
	} else if rs.Range.IsValid() {
		pos = rs.Range
	}
	elems := []ast.Node{}
	if l := exprListNode("expression_list", rangeLeftExprs(rs)); l != nil {
		elems = append(elems, l)
	}
	if rs.X != nil {
		elems = append(elems, rs.X)
	}
	return &syntheticListNode{kind: "range_clause", pos: pos, end: rs.X.End(), elems: elems, src: rs}
}

// recvParts decomposes a select communication statement into the grammar's
// receive_statement shape: for `case x, ok := <-ch` / `case x = <-ch` the
// left targets are the assignment LHS and the right is the <- unary
// expression; for `case <-ch` there is no left. ok=false for send
// statements and anything else.
func recvParts(comm ast.Stmt) (recv ast.Expr, left []ast.Expr, ok bool) {
	arrow := func(e ast.Expr) bool {
		u, isUnary := e.(*ast.UnaryExpr)
		return isUnary && u.Op == token.ARROW
	}
	switch c := comm.(type) {
	case *ast.ExprStmt:
		if arrow(c.X) {
			return c.X, nil, true
		}
	case *ast.AssignStmt:
		if len(c.Rhs) == 1 && arrow(c.Rhs[0]) {
			return c.Rhs[0], c.Lhs, true
		}
	}
	return nil, nil, false
}

// receiveNode wraps a receive communication statement as a
// receive_statement synthetic (left/right fields resolve via src).
func receiveNode(comm ast.Stmt) *syntheticListNode {
	recv, left, _ := recvParts(comm)
	elems := []ast.Node{}
	if l := exprListNode("expression_list", left); l != nil {
		elems = append(elems, l)
	}
	if recv != nil {
		elems = append(elems, recv)
	}
	return &syntheticListNode{kind: "receive_statement", pos: comm.Pos(), end: comm.End(), elems: elems, src: comm}
}

// commNode resolves a communication_case's communication child: the
// *ast.SendStmt itself for sends, a receive_statement wrapper for
// receives, the raw statement otherwise.
func commNode(comm ast.Stmt) ast.Node {
	if _, isSend := comm.(*ast.SendStmt); isSend {
		return comm
	}
	if _, _, ok := recvParts(comm); ok {
		return receiveNode(comm)
	}
	return comm
}

// typeSwitchParts decomposes a type-switch guard into the grammar's
// value (the asserted operand expression) and alias (the LHS names for
// `t := v.(type)` / `t = v.(type)`; nil for the bare `v.(type)` form).
func typeSwitchParts(ts *ast.TypeSwitchStmt) (value ast.Expr, alias []ast.Expr) {
	operand := func(e ast.Expr) ast.Expr {
		if ta, ok := e.(*ast.TypeAssertExpr); ok {
			return ta.X
		}
		return nil
	}
	switch a := ts.Assign.(type) {
	case *ast.ExprStmt:
		return operand(a.X), nil
	case *ast.AssignStmt:
		if len(a.Rhs) == 1 {
			return operand(a.Rhs[0]), a.Lhs
		}
	}
	return nil, nil
}

// funcResultTargets resolves a grammar `result` field: a parameter_list
// when results are parenthesized/multiple, the bare type node for a
// single unnamed result. Both shapes are offered (list first) so either
// tree-sitter spelling matches.
func funcResultTargets(results *ast.FieldList) []ast.Node {
	if results == nil {
		return nil
	}
	out := []ast.Node{results}
	if len(results.List) == 1 && len(results.List[0].Names) == 0 {
		out = append(out, results.List[0].Type)
	}
	return out
}

// nodeKindMatches reports whether node is an instance of query node type
// qtype. identifier/type_identifier/field_identifier all map to *ast.Ident;
// their distinction is enforced positionally by field resolution, not here.
func nodeKindMatches(qtype string, node ast.Node) bool {
	switch qtype {
	case "function_declaration":
		fn, ok := node.(*ast.FuncDecl)
		return ok && fn.Recv == nil
	case "method_declaration":
		fn, ok := node.(*ast.FuncDecl)
		return ok && fn.Recv != nil
	case "type_declaration":
		decl, ok := node.(*ast.GenDecl)
		return ok && decl.Tok == token.TYPE
	case "type_spec":
		_, ok := node.(*ast.TypeSpec)
		return ok
	case "import_declaration":
		decl, ok := node.(*ast.GenDecl)
		return ok && decl.Tok == token.IMPORT
	case "import_spec":
		_, ok := node.(*ast.ImportSpec)
		return ok
	case "var_declaration":
		decl, ok := node.(*ast.GenDecl)
		return ok && decl.Tok == token.VAR
	case "const_declaration":
		decl, ok := node.(*ast.GenDecl)
		return ok && decl.Tok == token.CONST
	case "var_spec", "const_spec":
		// Both are *ast.ValueSpec in go/ast; the VAR/CONST distinction is
		// enforced positionally (candidateNodes / childCandidates by
		// parent declaration), not here.
		_, ok := node.(*ast.ValueSpec)
		return ok
	case "assignment_statement":
		st, ok := node.(*ast.AssignStmt)
		return ok && st.Tok != token.DEFINE
	case "short_var_declaration":
		st, ok := node.(*ast.AssignStmt)
		return ok && st.Tok == token.DEFINE
	case "composite_literal":
		_, ok := node.(*ast.CompositeLit)
		return ok
	case "keyed_element":
		_, ok := node.(*ast.KeyValueExpr)
		return ok
	case "func_literal":
		_, ok := node.(*ast.FuncLit)
		return ok
	case "expression_statement":
		_, ok := node.(*ast.ExprStmt)
		return ok
	case "binary_expression":
		_, ok := node.(*ast.BinaryExpr)
		return ok
	case "unary_expression":
		_, ok := node.(*ast.UnaryExpr)
		return ok
	case "index_expression":
		switch node.(type) {
		case *ast.IndexExpr, *ast.IndexListExpr:
			return true
		}
		return false
	case "slice_expression":
		_, ok := node.(*ast.SliceExpr)
		return ok
	case "type_assertion_expression":
		_, ok := node.(*ast.TypeAssertExpr)
		return ok
	case "parenthesized_expression":
		_, ok := node.(*ast.ParenExpr)
		return ok
	case "return_statement":
		_, ok := node.(*ast.ReturnStmt)
		return ok
	case "defer_statement":
		_, ok := node.(*ast.DeferStmt)
		return ok
	case "go_statement":
		_, ok := node.(*ast.GoStmt)
		return ok
	case "block":
		_, ok := node.(*ast.BlockStmt)
		return ok
	case "if_statement":
		_, ok := node.(*ast.IfStmt)
		return ok
	case "for_statement":
		switch node.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return true
		}
		return false
	case "for_clause", "range_clause", "receive_statement":
		syn, ok := node.(*syntheticListNode)
		return ok && syn.kind == qtype
	case "expression_switch_statement":
		_, ok := node.(*ast.SwitchStmt)
		return ok
	case "type_switch_statement":
		_, ok := node.(*ast.TypeSwitchStmt)
		return ok
	case "expression_case", "type_case":
		// Both are *ast.CaseClause in go/ast; the expression/type
		// distinction is enforced positionally (candidateNodes /
		// childCandidates by parent switch), not here.
		_, ok := node.(*ast.CaseClause)
		return ok
	case "default_case":
		switch c := node.(type) {
		case *ast.CaseClause:
			return c.List == nil
		case *ast.CommClause:
			return c.Comm == nil
		}
		return false
	case "select_statement":
		_, ok := node.(*ast.SelectStmt)
		return ok
	case "communication_case":
		c, ok := node.(*ast.CommClause)
		return ok && c.Comm != nil
	case "send_statement":
		_, ok := node.(*ast.SendStmt)
		return ok
	case "inc_statement":
		st, ok := node.(*ast.IncDecStmt)
		return ok && st.Tok == token.INC
	case "dec_statement":
		st, ok := node.(*ast.IncDecStmt)
		return ok && st.Tok == token.DEC
	case "break_statement":
		st, ok := node.(*ast.BranchStmt)
		return ok && st.Tok == token.BREAK
	case "continue_statement":
		st, ok := node.(*ast.BranchStmt)
		return ok && st.Tok == token.CONTINUE
	case "fallthrough_statement":
		st, ok := node.(*ast.BranchStmt)
		return ok && st.Tok == token.FALLTHROUGH
	case "goto_statement":
		st, ok := node.(*ast.BranchStmt)
		return ok && st.Tok == token.GOTO
	case "labeled_statement":
		_, ok := node.(*ast.LabeledStmt)
		return ok
	case "expression_list", "argument_list", "literal_value", "literal_element", "import_spec_list", "var_spec_list":
		syn, ok := node.(*syntheticListNode)
		return ok && syn.kind == qtype
	case "call_expression":
		_, ok := node.(*ast.CallExpr)
		return ok
	case "selector_expression":
		_, ok := node.(*ast.SelectorExpr)
		return ok
	case "struct_type":
		_, ok := node.(*ast.StructType)
		return ok
	case "interface_type":
		_, ok := node.(*ast.InterfaceType)
		return ok
	case "field_declaration", "parameter_declaration":
		_, ok := node.(*ast.Field)
		return ok
	case "field_declaration_list", "parameter_list":
		_, ok := node.(*ast.FieldList)
		return ok
	case "identifier", "type_identifier", "field_identifier", "label_name":
		// label_name is positionally restricted by candidateNodes /
		// childCandidates (label idents only), like the other ident kinds.
		_, ok := node.(*ast.Ident)
		return ok
	case "true", "false", "nil", "iota":
		id, ok := node.(*ast.Ident)
		return ok && id.Name == qtype
	case "string_literal":
		lit, ok := node.(*ast.BasicLit)
		return ok && lit.Kind == token.STRING
	case "interpreted_string_literal":
		lit, ok := node.(*ast.BasicLit)
		return ok && lit.Kind == token.STRING && strings.HasPrefix(lit.Value, "\"")
	case "raw_string_literal":
		lit, ok := node.(*ast.BasicLit)
		return ok && lit.Kind == token.STRING && strings.HasPrefix(lit.Value, "`")
	case "int_literal":
		lit, ok := node.(*ast.BasicLit)
		return ok && lit.Kind == token.INT
	case "float_literal":
		lit, ok := node.(*ast.BasicLit)
		return ok && lit.Kind == token.FLOAT
	case "rune_literal":
		lit, ok := node.(*ast.BasicLit)
		return ok && lit.Kind == token.CHAR
	default:
		return false
	}
}

// candidateNodes collects, in source order, every node in file that could
// match a root pattern of type qtype.
func candidateNodes(qtype string, file *ast.File) []ast.Node {
	var out []ast.Node
	switch qtype {
	case "function_declaration", "method_declaration":
		for _, decl := range file.Decls {
			if nodeKindMatches(qtype, decl) {
				out = append(out, decl)
			}
		}
		return out
	case "field_declaration":
		ast.Inspect(file, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok || st.Fields == nil {
				return true
			}
			for _, f := range st.Fields.List {
				out = append(out, f)
			}
			return true
		})
		return out
	case "parameter_declaration":
		ast.Inspect(file, func(n ast.Node) bool {
			ft, ok := n.(*ast.FuncType)
			if !ok || ft.Params == nil {
				return true
			}
			for _, f := range ft.Params.List {
				out = append(out, f)
			}
			return true
		})
		return out
	case "parameter_list":
		ast.Inspect(file, func(n ast.Node) bool {
			if ft, ok := n.(*ast.FuncType); ok && ft.Params != nil {
				out = append(out, ft.Params)
			}
			return true
		})
		return out
	case "field_declaration_list":
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.StructType:
				if x.Fields != nil {
					out = append(out, x.Fields)
				}
			case *ast.InterfaceType:
				if x.Methods != nil {
					out = append(out, x.Methods)
				}
			}
			return true
		})
		return out
	case "type_identifier":
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.TypeSpec:
				out = append(out, x.Name)
				if id, ok := x.Type.(*ast.Ident); ok {
					out = append(out, id)
				}
			case *ast.Field:
				if id, ok := x.Type.(*ast.Ident); ok {
					out = append(out, id)
				}
			}
			return true
		})
		return out
	case "field_identifier":
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				out = append(out, x.Sel)
			case *ast.StructType:
				if x.Fields != nil {
					for _, f := range x.Fields.List {
						for _, name := range f.Names {
							out = append(out, name)
						}
					}
				}
			}
			return true
		})
		return out
	case "label_name":
		// Only idents in label position: a labeled statement's label and
		// the optional label of goto/break/continue branch statements.
		// (Without this, the default walk would match every *ast.Ident.)
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.LabeledStmt:
				out = append(out, x.Label)
			case *ast.BranchStmt:
				if x.Label != nil {
					out = append(out, x.Label)
				}
			}
			return true
		})
		return out
	case "import_declaration", "var_declaration", "const_declaration":
		ast.Inspect(file, func(n ast.Node) bool {
			if n != nil && nodeKindMatches(qtype, n) {
				out = append(out, n)
			}
			return true
		})
		return out
	case "import_spec":
		ast.Inspect(file, func(n ast.Node) bool {
			if spec, ok := n.(*ast.ImportSpec); ok {
				out = append(out, spec)
			}
			return true
		})
		return out
	case "var_spec", "const_spec":
		wantTok := token.VAR
		if qtype == "const_spec" {
			wantTok = token.CONST
		}
		ast.Inspect(file, func(n ast.Node) bool {
			decl, ok := n.(*ast.GenDecl)
			if !ok || decl.Tok != wantTok {
				return true
			}
			for _, spec := range decl.Specs {
				out = append(out, spec)
			}
			return true
		})
		return out
	case "import_spec_list", "var_spec_list":
		wantTok := token.IMPORT
		kind := "import_spec_list"
		if qtype == "var_spec_list" {
			wantTok = token.VAR
			kind = "var_spec_list"
		}
		ast.Inspect(file, func(n ast.Node) bool {
			decl, ok := n.(*ast.GenDecl)
			if !ok || decl.Tok != wantTok || !decl.Lparen.IsValid() {
				return true
			}
			out = append(out, specListNode(kind, decl.Specs, decl.Lparen, decl.Rparen+1))
			return true
		})
		return out
	case "expression_list":
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				if l := exprListNode("expression_list", x.Lhs); l != nil {
					out = append(out, l)
				}
				if r := exprListNode("expression_list", x.Rhs); r != nil {
					out = append(out, r)
				}
			case *ast.ValueSpec:
				if l := exprListNode("expression_list", x.Values); l != nil {
					out = append(out, l)
				}
			case *ast.ReturnStmt:
				if l := exprListNode("expression_list", x.Results); l != nil {
					out = append(out, l)
				}
			}
			return true
		})
		return out
	case "argument_list":
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if l := exprListNode("argument_list", call.Args); l != nil {
				l.pos = call.Lparen
				l.end = call.Rparen + 1
				out = append(out, l)
			} else {
				out = append(out, &syntheticListNode{kind: "argument_list", pos: call.Lparen, end: call.Rparen + 1})
			}
			return true
		})
		return out
	case "literal_value":
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.CompositeLit); ok {
				out = append(out, literalValueNode(lit))
			}
			return true
		})
		return out
	case "literal_element":
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			for _, e := range lit.Elts {
				if _, keyed := e.(*ast.KeyValueExpr); !keyed {
					out = append(out, literalElementNode(e))
				}
			}
			return true
		})
		return out
	case "for_clause":
		ast.Inspect(file, func(n ast.Node) bool {
			if fs, ok := n.(*ast.ForStmt); ok && forClauseForm(fs) {
				out = append(out, forClauseNode(fs))
			}
			return true
		})
		return out
	case "range_clause":
		ast.Inspect(file, func(n ast.Node) bool {
			if rs, ok := n.(*ast.RangeStmt); ok {
				out = append(out, rangeClauseNode(rs))
			}
			return true
		})
		return out
	case "receive_statement":
		ast.Inspect(file, func(n ast.Node) bool {
			if c, ok := n.(*ast.CommClause); ok && c.Comm != nil {
				if _, _, isRecv := recvParts(c.Comm); isRecv {
					out = append(out, receiveNode(c.Comm))
				}
			}
			return true
		})
		return out
	case "expression_case", "type_case":
		// CaseClause.List holds value expressions under a SwitchStmt
		// and type expressions under a TypeSwitchStmt.
		var wantTypeSwitch bool
		if qtype == "type_case" {
			wantTypeSwitch = true
		}
		ast.Inspect(file, func(n ast.Node) bool {
			var body *ast.BlockStmt
			switch s := n.(type) {
			case *ast.SwitchStmt:
				if !wantTypeSwitch {
					body = s.Body
				}
			case *ast.TypeSwitchStmt:
				if wantTypeSwitch {
					body = s.Body
				}
			}
			if body == nil {
				return true
			}
			for _, stmt := range body.List {
				if c, ok := stmt.(*ast.CaseClause); ok && c.List != nil {
					out = append(out, c)
				}
			}
			return true
		})
		return out
	default:
		ast.Inspect(file, func(n ast.Node) bool {
			if n != nil && nodeKindMatches(qtype, n) {
				out = append(out, n)
			}
			return true
		})
		return out
	}
}

// fieldTargets resolves a field: constraint of query node qtype against the
// concrete AST node. Validation has already whitelisted the field name;
// resolution returns the candidate target node(s) the sub-pattern must match.
func fieldTargets(qtype string, node ast.Node, field string) []ast.Node {
	switch qtype {
	case "function_declaration", "method_declaration":
		fn, ok := node.(*ast.FuncDecl)
		if !ok {
			return nil
		}
		switch field {
		case "name":
			return []ast.Node{fn.Name}
		case "receiver":
			if fn.Recv != nil {
				return []ast.Node{fn.Recv}
			}
		case "parameters":
			if fn.Type != nil && fn.Type.Params != nil {
				return []ast.Node{fn.Type.Params}
			}
		case "result":
			if fn.Type != nil {
				return funcResultTargets(fn.Type.Results)
			}
		case "body":
			if fn.Body != nil {
				return []ast.Node{fn.Body}
			}
		}
	case "type_declaration":
		decl, ok := node.(*ast.GenDecl)
		if !ok {
			return nil
		}
		// Tolerant shorthand: (type_declaration name: (identifier) @name)
		// resolves to each type_spec's name.
		var out []ast.Node
		for _, spec := range decl.Specs {
			if ts, ok := spec.(*ast.TypeSpec); ok {
				out = append(out, ts.Name)
			}
		}
		return out
	case "type_spec":
		ts, ok := node.(*ast.TypeSpec)
		if !ok {
			return nil
		}
		switch field {
		case "name":
			return []ast.Node{ts.Name}
		case "type":
			return []ast.Node{ts.Type}
		}
	case "call_expression":
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return nil
		}
		switch field {
		case "function":
			return []ast.Node{call.Fun}
		case "arguments":
			if len(call.Args) == 0 {
				return []ast.Node{&syntheticListNode{kind: "argument_list", pos: call.Lparen, end: call.Rparen + 1}}
			}
			l := exprListNode("argument_list", call.Args)
			l.pos = call.Lparen
			l.end = call.Rparen + 1
			return []ast.Node{l}
		}
		return nil
	case "import_spec":
		spec, ok := node.(*ast.ImportSpec)
		if !ok {
			return nil
		}
		switch field {
		case "name":
			if spec.Name != nil {
				return []ast.Node{spec.Name}
			}
		case "path":
			if spec.Path != nil {
				return []ast.Node{spec.Path}
			}
		}
		return nil
	case "var_spec", "const_spec":
		spec, ok := node.(*ast.ValueSpec)
		if !ok {
			return nil
		}
		switch field {
		case "name":
			out := make([]ast.Node, 0, len(spec.Names))
			for _, name := range spec.Names {
				out = append(out, name)
			}
			return out
		case "type":
			if spec.Type != nil {
				return []ast.Node{spec.Type}
			}
		case "value":
			return exprFieldTargets("expression_list", spec.Values)
		}
		return nil
	case "assignment_statement", "short_var_declaration":
		st, ok := node.(*ast.AssignStmt)
		if !ok {
			return nil
		}
		switch field {
		case "left":
			return exprFieldTargets("expression_list", st.Lhs)
		case "right":
			return exprFieldTargets("expression_list", st.Rhs)
		}
		return nil
	case "composite_literal":
		lit, ok := node.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		switch field {
		case "type":
			if lit.Type != nil {
				return []ast.Node{lit.Type}
			}
		case "body":
			return []ast.Node{literalValueNode(lit)}
		}
		return nil
	case "keyed_element":
		kv, ok := node.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		switch field {
		case "key":
			return []ast.Node{literalElementNode(kv.Key), kv.Key}
		case "value":
			return []ast.Node{literalElementNode(kv.Value), kv.Value}
		}
		return nil
	case "func_literal":
		fn, ok := node.(*ast.FuncLit)
		if !ok || fn.Type == nil {
			return nil
		}
		switch field {
		case "parameters":
			if fn.Type.Params != nil {
				return []ast.Node{fn.Type.Params}
			}
		case "result":
			return funcResultTargets(fn.Type.Results)
		case "body":
			if fn.Body != nil {
				return []ast.Node{fn.Body}
			}
		}
		return nil
	case "binary_expression":
		bin, ok := node.(*ast.BinaryExpr)
		if !ok {
			return nil
		}
		switch field {
		case "left":
			return []ast.Node{bin.X}
		case "right":
			return []ast.Node{bin.Y}
		}
		return nil
	case "unary_expression":
		u, ok := node.(*ast.UnaryExpr)
		if !ok || field != "operand" {
			return nil
		}
		return []ast.Node{u.X}
	case "index_expression":
		switch ix := node.(type) {
		case *ast.IndexExpr:
			switch field {
			case "operand":
				return []ast.Node{ix.X}
			case "index":
				return []ast.Node{ix.Index}
			}
		case *ast.IndexListExpr:
			switch field {
			case "operand":
				return []ast.Node{ix.X}
			case "index":
				return exprFieldTargets("expression_list", ix.Indices)
			}
		}
		return nil
	case "slice_expression":
		sl, ok := node.(*ast.SliceExpr)
		if !ok {
			return nil
		}
		switch field {
		case "operand":
			return []ast.Node{sl.X}
		case "start":
			if sl.Low != nil {
				return []ast.Node{sl.Low}
			}
		case "end":
			if sl.High != nil {
				return []ast.Node{sl.High}
			}
		case "capacity":
			if sl.Max != nil {
				return []ast.Node{sl.Max}
			}
		}
		return nil
	case "type_assertion_expression":
		ta, ok := node.(*ast.TypeAssertExpr)
		if !ok {
			return nil
		}
		switch field {
		case "operand":
			return []ast.Node{ta.X}
		case "type":
			if ta.Type != nil {
				return []ast.Node{ta.Type}
			}
		}
		return nil
	case "selector_expression":
		sel, ok := node.(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		switch field {
		case "operand":
			return []ast.Node{sel.X}
		case "field":
			return []ast.Node{sel.Sel}
		}
	case "field_declaration", "parameter_declaration":
		f, ok := node.(*ast.Field)
		if !ok {
			return nil
		}
		switch field {
		case "name":
			out := make([]ast.Node, 0, len(f.Names))
			for _, name := range f.Names {
				out = append(out, name)
			}
			return out
		case "type":
			return []ast.Node{f.Type}
		}
	case "if_statement":
		st, ok := node.(*ast.IfStmt)
		if !ok {
			return nil
		}
		switch field {
		case "initializer":
			if st.Init != nil {
				return []ast.Node{st.Init}
			}
		case "condition":
			return []ast.Node{st.Cond}
		case "consequence":
			return []ast.Node{st.Body}
		case "alternative":
			if st.Else != nil {
				return []ast.Node{st.Else}
			}
		}
		return nil
	case "for_statement":
		// Grammar field: body. initializer/condition/update are the
		// documented pure-Go flattened convenience (grammar: for_clause
		// fields; cgo rejects them here) resolved from the same slots.
		switch st := node.(type) {
		case *ast.ForStmt:
			switch field {
			case "body":
				return []ast.Node{st.Body}
			case "initializer":
				if st.Init != nil {
					return []ast.Node{st.Init}
				}
			case "condition":
				if st.Cond != nil {
					return []ast.Node{st.Cond}
				}
			case "update":
				if st.Post != nil {
					return []ast.Node{st.Post}
				}
			}
		case *ast.RangeStmt:
			if field == "body" {
				return []ast.Node{st.Body}
			}
		}
		return nil
	case "for_clause":
		syn, ok := node.(*syntheticListNode)
		if !ok {
			return nil
		}
		st, ok := syn.src.(*ast.ForStmt)
		if !ok {
			return nil
		}
		switch field {
		case "initializer":
			if st.Init != nil {
				return []ast.Node{st.Init}
			}
		case "condition":
			if st.Cond != nil {
				return []ast.Node{st.Cond}
			}
		case "update":
			if st.Post != nil {
				return []ast.Node{st.Post}
			}
		}
		return nil
	case "range_clause":
		syn, ok := node.(*syntheticListNode)
		if !ok {
			return nil
		}
		st, ok := syn.src.(*ast.RangeStmt)
		if !ok {
			return nil
		}
		switch field {
		case "left":
			return exprFieldTargets("expression_list", rangeLeftExprs(st))
		case "right":
			if st.X != nil {
				return []ast.Node{st.X}
			}
		}
		return nil
	case "expression_switch_statement":
		st, ok := node.(*ast.SwitchStmt)
		if !ok {
			return nil
		}
		switch field {
		case "initializer":
			if st.Init != nil {
				return []ast.Node{st.Init}
			}
		case "value":
			if st.Tag != nil {
				return []ast.Node{st.Tag}
			}
		}
		return nil
	case "expression_case":
		c, ok := node.(*ast.CaseClause)
		if !ok || field != "value" {
			return nil
		}
		return exprFieldTargets("expression_list", c.List)
	case "type_switch_statement":
		st, ok := node.(*ast.TypeSwitchStmt)
		if !ok {
			return nil
		}
		switch field {
		case "initializer":
			if st.Init != nil {
				return []ast.Node{st.Init}
			}
		case "alias":
			_, alias := typeSwitchParts(st)
			return exprFieldTargets("expression_list", alias)
		case "value":
			if v, _ := typeSwitchParts(st); v != nil {
				return []ast.Node{v}
			}
		}
		return nil
	case "type_case":
		c, ok := node.(*ast.CaseClause)
		if !ok || field != "type" {
			return nil
		}
		out := make([]ast.Node, 0, len(c.List))
		for _, t := range c.List {
			out = append(out, t)
		}
		return out
	case "communication_case":
		c, ok := node.(*ast.CommClause)
		if !ok || field != "communication" || c.Comm == nil {
			return nil
		}
		return []ast.Node{commNode(c.Comm)}
	case "send_statement":
		st, ok := node.(*ast.SendStmt)
		if !ok {
			return nil
		}
		switch field {
		case "channel":
			return []ast.Node{st.Chan}
		case "value":
			return []ast.Node{st.Value}
		}
		return nil
	case "receive_statement":
		syn, ok := node.(*syntheticListNode)
		if !ok {
			return nil
		}
		comm, ok := syn.src.(ast.Stmt)
		if !ok {
			return nil
		}
		recv, left, isRecv := recvParts(comm)
		if !isRecv {
			return nil
		}
		switch field {
		case "left":
			return exprFieldTargets("expression_list", left)
		case "right":
			return []ast.Node{recv}
		}
		return nil
	case "labeled_statement":
		ls, ok := node.(*ast.LabeledStmt)
		if !ok || field != "label" {
			return nil
		}
		return []ast.Node{ls.Label}
	}
	return nil
}

// childCandidates returns nodes inside node that an unfielded child pattern
// may match. Direct syntactic children are preferred for the composite
// shapes the dialect documents (type_declaration > type_spec, struct fields);
// anything else falls back to a descendant search, which is more permissive
// than tree-sitter's direct-child rule but keeps (type_declaration
// (type_spec ...)) and similar nestings working across go/ast's flatter tree.
func childCandidates(parentType string, node ast.Node, child *queryNode) []ast.Node {
	switch parentType {
	case "expression_list", "argument_list", "import_spec_list", "var_spec_list", "literal_element", "for_clause", "range_clause", "receive_statement":
		// Synthetic parents are handled here, before the ast.Inspect
		// descendant fallback (which cannot walk synthetic nodes).
		syn, ok := node.(*syntheticListNode)
		if !ok {
			return nil
		}
		return syn.elems
	case "literal_value":
		syn, ok := node.(*syntheticListNode)
		if !ok {
			return nil
		}
		out := make([]ast.Node, 0, len(syn.elems))
		for _, e := range syn.elems {
			if _, keyed := e.(*ast.KeyValueExpr); keyed {
				out = append(out, e)
			} else if expr, ok := e.(ast.Expr); ok {
				out = append(out, literalElementNode(expr))
			}
		}
		return out
	case "import_declaration":
		decl, ok := node.(*ast.GenDecl)
		if !ok {
			return nil
		}
		switch child.Type {
		case "import_spec":
			out := make([]ast.Node, 0, len(decl.Specs))
			for _, spec := range decl.Specs {
				out = append(out, spec)
			}
			return out
		case "import_spec_list":
			if decl.Lparen.IsValid() {
				return []ast.Node{specListNode("import_spec_list", decl.Specs, decl.Lparen, decl.Rparen+1)}
			}
			return nil
		}
	case "var_declaration":
		decl, ok := node.(*ast.GenDecl)
		if !ok {
			return nil
		}
		switch child.Type {
		case "var_spec":
			out := make([]ast.Node, 0, len(decl.Specs))
			for _, spec := range decl.Specs {
				out = append(out, spec)
			}
			return out
		case "var_spec_list":
			if decl.Lparen.IsValid() {
				return []ast.Node{specListNode("var_spec_list", decl.Specs, decl.Lparen, decl.Rparen+1)}
			}
			return nil
		case "const_spec":
			return nil
		}
	case "const_declaration":
		decl, ok := node.(*ast.GenDecl)
		if !ok {
			return nil
		}
		switch child.Type {
		case "const_spec":
			out := make([]ast.Node, 0, len(decl.Specs))
			for _, spec := range decl.Specs {
				out = append(out, spec)
			}
			return out
		case "var_spec":
			return nil
		}
	case "composite_literal":
		lit, ok := node.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		if child.Type == "literal_value" {
			return []ast.Node{literalValueNode(lit)}
		}
	case "keyed_element":
		kv, ok := node.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		// The bundled cgo grammar gives keyed_element unfielded
		// literal_element children; offer the wrappers first, then the
		// raw key/value expressions for direct child patterns.
		return []ast.Node{literalElementNode(kv.Key), kv.Key, literalElementNode(kv.Value), kv.Value}
	case "expression_statement":
		st, ok := node.(*ast.ExprStmt)
		if !ok {
			return nil
		}
		return []ast.Node{st.X}
	case "parenthesized_expression":
		paren, ok := node.(*ast.ParenExpr)
		if !ok {
			return nil
		}
		return []ast.Node{paren.X}
	case "return_statement":
		ret, ok := node.(*ast.ReturnStmt)
		if !ok {
			return nil
		}
		return exprFieldTargets("expression_list", ret.Results)
	case "defer_statement":
		st, ok := node.(*ast.DeferStmt)
		if !ok || st.Call == nil {
			return nil
		}
		return []ast.Node{st.Call}
	case "go_statement":
		st, ok := node.(*ast.GoStmt)
		if !ok || st.Call == nil {
			return nil
		}
		return []ast.Node{st.Call}
	case "block":
		blk, ok := node.(*ast.BlockStmt)
		if !ok {
			return nil
		}
		out := make([]ast.Node, 0, len(blk.List))
		for _, stmt := range blk.List {
			out = append(out, stmt)
		}
		return out
	case "type_declaration":
		decl, ok := node.(*ast.GenDecl)
		if !ok {
			return nil
		}
		if child.Type == "type_spec" {
			out := make([]ast.Node, 0, len(decl.Specs))
			for _, spec := range decl.Specs {
				out = append(out, spec)
			}
			return out
		}
	case "struct_type":
		st, ok := node.(*ast.StructType)
		if !ok || st.Fields == nil {
			return nil
		}
		switch child.Type {
		case "field_declaration_list":
			return []ast.Node{st.Fields}
		case "field_declaration":
			out := make([]ast.Node, 0, len(st.Fields.List))
			for _, f := range st.Fields.List {
				out = append(out, f)
			}
			return out
		}
	case "field_declaration_list", "parameter_list":
		list, ok := node.(*ast.FieldList)
		if !ok || list == nil {
			return nil
		}
		out := make([]ast.Node, 0, len(list.List))
		for _, f := range list.List {
			out = append(out, f)
		}
		return out
	case "if_statement":
		st, ok := node.(*ast.IfStmt)
		if !ok {
			return nil
		}
		var out []ast.Node
		if st.Init != nil {
			out = append(out, st.Init)
		}
		out = append(out, st.Cond, st.Body)
		if st.Else != nil {
			out = append(out, st.Else)
		}
		return out
	case "for_statement":
		switch st := node.(type) {
		case *ast.ForStmt:
			if forClauseForm(st) {
				return []ast.Node{forClauseNode(st), st.Body}
			}
			var out []ast.Node
			if st.Cond != nil {
				out = append(out, st.Cond)
			}
			out = append(out, st.Body)
			return out
		case *ast.RangeStmt:
			return []ast.Node{rangeClauseNode(st), st.Body}
		}
		return nil
	case "expression_switch_statement":
		st, ok := node.(*ast.SwitchStmt)
		if !ok || st.Body == nil {
			return nil
		}
		if child.Type == "type_case" || child.Type == "communication_case" {
			return nil
		}
		out := make([]ast.Node, 0, len(st.Body.List))
		for _, stmt := range st.Body.List {
			out = append(out, stmt)
		}
		return out
	case "type_switch_statement":
		st, ok := node.(*ast.TypeSwitchStmt)
		if !ok || st.Body == nil {
			return nil
		}
		if child.Type == "expression_case" || child.Type == "communication_case" {
			return nil
		}
		out := make([]ast.Node, 0, len(st.Body.List))
		for _, stmt := range st.Body.List {
			out = append(out, stmt)
		}
		return out
	case "select_statement":
		st, ok := node.(*ast.SelectStmt)
		if !ok || st.Body == nil {
			return nil
		}
		if child.Type == "expression_case" || child.Type == "type_case" {
			return nil
		}
		out := make([]ast.Node, 0, len(st.Body.List))
		for _, stmt := range st.Body.List {
			out = append(out, stmt)
		}
		return out
	case "expression_case", "type_case":
		c, ok := node.(*ast.CaseClause)
		if !ok {
			return nil
		}
		out := make([]ast.Node, 0, len(c.Body))
		for _, stmt := range c.Body {
			out = append(out, stmt)
		}
		return out
	case "default_case":
		switch c := node.(type) {
		case *ast.CaseClause:
			out := make([]ast.Node, 0, len(c.Body))
			for _, stmt := range c.Body {
				out = append(out, stmt)
			}
			return out
		case *ast.CommClause:
			out := make([]ast.Node, 0, len(c.Body))
			for _, stmt := range c.Body {
				out = append(out, stmt)
			}
			return out
		}
		return nil
	case "communication_case":
		c, ok := node.(*ast.CommClause)
		if !ok {
			return nil
		}
		out := []ast.Node{}
		if c.Comm != nil {
			out = append(out, commNode(c.Comm))
		}
		for _, stmt := range c.Body {
			out = append(out, stmt)
		}
		return out
	case "send_statement":
		st, ok := node.(*ast.SendStmt)
		if !ok {
			return nil
		}
		return []ast.Node{st.Chan, st.Value}
	case "inc_statement", "dec_statement":
		st, ok := node.(*ast.IncDecStmt)
		if !ok {
			return nil
		}
		return []ast.Node{st.X}
	case "break_statement", "continue_statement", "goto_statement":
		st, ok := node.(*ast.BranchStmt)
		if !ok || st.Label == nil {
			return nil
		}
		return []ast.Node{st.Label}
	case "labeled_statement":
		ls, ok := node.(*ast.LabeledStmt)
		if !ok {
			return nil
		}
		// Bundled grammar: label: is fielded, the statement child is not;
		// unfielded child patterns may match either direct child.
		return []ast.Node{ls.Label, ls.Stmt}
	}
	// Descendant fallback (excludes node itself). Synthetic nodes have no
	// go/ast descendants to walk; their elements are the candidates.
	if syn, ok := node.(*syntheticListNode); ok {
		return syn.elems
	}
	var out []ast.Node
	ast.Inspect(node, func(n ast.Node) bool {
		if n != nil && n != node {
			out = append(out, n)
		}
		return true
	})
	return out
}

// matchQueryNode matches q against node, returning every capture instance
// collected from q and its descendants on success.
func matchQueryNode(q *queryNode, node ast.Node) ([]captureInstance, bool) {
	if !nodeKindMatches(q.Type, node) {
		return nil, false
	}
	var caps []captureInstance
	for _, field := range q.Fields {
		matched := false
		for _, target := range fieldTargets(q.Type, node, field.Name) {
			if sub, ok := matchQueryNode(field.Node, target); ok {
				caps = append(caps, sub...)
				matched = true
				break
			}
		}
		if !matched {
			return nil, false
		}
	}
	for _, child := range q.Children {
		matched := false
		for _, cand := range childCandidates(q.Type, node, child) {
			if sub, ok := matchQueryNode(child, cand); ok {
				caps = append(caps, sub...)
				matched = true
				break
			}
		}
		if !matched {
			return nil, false
		}
	}
	for _, name := range q.Captures {
		caps = append(caps, captureInstance{name: name, node: node})
	}
	return caps, true
}

// matchSource parses src as Go and runs every root pattern over it,
// mirroring the cgo engine's hit construction: captures deduplicated by
// name in capture-position order, span = union of captured nodes, snippet
// capped at 12 lines, matches with no captures skipped.
func (e *matchEngine) matchSource(ctx context.Context, roots []*queryNode, path, src string, limit int) ([]codeMatchHit, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(src, "\n")
	var hits []codeMatchHit
	seen := map[string]bool{}
	for _, root := range roots {
		for _, cand := range candidateNodes(root.Type, file) {
			if limit > 0 && len(hits) >= limit {
				return hits, nil
			}
			if ctx.Err() != nil {
				return hits, ctx.Err()
			}
			caps, ok := matchQueryNode(root, cand)
			if !ok || len(caps) == 0 {
				continue
			}
			// Order captures by position, outermost first on ties — the
			// same left-to-right order tree-sitter reports captures in.
			sort.SliceStable(caps, func(i, j int) bool {
				pi, pj := caps[i].node.Pos(), caps[j].node.Pos()
				if pi != pj {
					return pi < pj
				}
				return caps[i].node.End() > caps[j].node.End()
			})
			names := make([]string, 0, len(caps))
			seenNames := map[string]bool{}
			start := caps[0].node.Pos()
			end := caps[0].node.End()
			for _, c := range caps {
				if c.node.Pos() < start {
					start = c.node.Pos()
				}
				if c.node.End() > end {
					end = c.node.End()
				}
				if !seenNames[c.name] {
					seenNames[c.name] = true
					names = append(names, c.name)
				}
			}
			startLine := fset.Position(start).Line
			endLine := startLine
			if end > start {
				endLine = fset.Position(end - 1).Line
			}
			key := fmt.Sprintf("%s|%d|%d|%s", path, startLine, endLine, strings.Join(names, ","))
			if seen[key] {
				continue
			}
			seen[key] = true

			const maxSnippetLines = 12
			lo := startLine - 1
			if lo < 0 {
				lo = 0
			}
			if endLine > len(lines) {
				endLine = len(lines)
			}
			snippetLines := lines[lo:endLine]
			if len(snippetLines) > maxSnippetLines {
				snippetLines = append(append([]string{}, snippetLines[:maxSnippetLines]...), "... (truncated)")
			}
			hits = append(hits, codeMatchHit{
				File:      path,
				StartLine: startLine,
				EndLine:   endLine,
				Captures:  names,
				Snippet:   strings.Join(snippetLines, "\n"),
			})
		}
	}
	return hits, nil
}

func runCodeMatch(ctx context.Context, root, pattern, language string, limit int) (string, error) {
	switch language {
	case "", "go":
		// Pure-Go build: Go files only (see compileGoQuery for the dialect).
	case "python", "typescript", "tsx":
		return "", fmt.Errorf("language %q: %s", language, codeMatchMissing)
	default:
		return "", fmt.Errorf("unsupported language %q (supported: go in this CGO_ENABLED=0 build; python, typescript, tsx require a cgo build)", language)
	}
	// Compile (parse + validate) before walking, as the cgo path does, so a
	// malformed or unsupported pattern fails fast instead of after a scan.
	roots, err := compileGoQuery(pattern, language)
	if err != nil {
		return "", err
	}
	engine := newMatchEngine()
	var allHits []codeMatchHit
	filesScanned := 0
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" || name == ".reflect" || name == "__pycache__" || name == "dist" || name == "target" {
				return filepath.SkipDir
			}
			return nil
		}
		// Go files only in this build; other extensions are not scanned and
		// not counted, exactly as unconfigured grammars are skipped in cgo.
		langName, ok := codeMatchExtLang[strings.ToLower(filepath.Ext(path))]
		if !ok || langName != "go" || len(allHits) >= limit {
			return nil
		}
		src, err := os.ReadFile(path) // #nosec G304 -- workspace-relative walk path
		if err != nil {
			return nil
		}
		filesScanned++
		hits, err := engine.matchSource(ctx, roots, path, string(src), limit-len(allHits))
		if err == nil {
			allHits = append(allHits, hits...)
		}
		return nil
	})
	if walkErr != nil {
		return "", fmt.Errorf("walk: %w", walkErr)
	}
	sort.SliceStable(allHits, func(i, j int) bool {
		if allHits[i].File != allHits[j].File {
			return allHits[i].File < allHits[j].File
		}
		return allHits[i].StartLine < allHits[j].StartLine
	})
	payload := map[string]interface{}{"pattern": pattern, "files_scanned": filesScanned, "matches": len(allHits), "truncated": len(allHits) >= limit, "hits": allHits}
	out, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out), nil
}
