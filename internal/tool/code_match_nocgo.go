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
	case "identifier", "type_identifier", "field_identifier":
		_, ok := node.(*ast.Ident)
		return ok
	case "string_literal":
		lit, ok := node.(*ast.BasicLit)
		return ok && lit.Kind == token.STRING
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
			if fn.Type != nil && fn.Type.Results != nil {
				return []ast.Node{fn.Type.Results}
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
		if !ok || field != "function" {
			return nil
		}
		return []ast.Node{call.Fun}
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
	}
	// Descendant fallback (excludes node itself).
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
