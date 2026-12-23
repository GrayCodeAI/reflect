package testaudit

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// zeroAssertionBaseline is the number of Test* functions without an assertion
// as of this writing. The guard fails when the count grows, so new tests cannot
// silently add to the debt; reduce the baseline as tests are fixed.
const zeroAssertionBaseline = 160

// asserting returns the functions and methods of a package's tests that can fail
// a test: they call t.Error, require.* or the like, or a helper that does.
func asserting(files []*ast.File) map[string]bool {
	calls := map[string][]string{}
	found := map[string]bool{}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch callee := call.Fun.(type) {
				case *ast.Ident:
					calls[fn.Name.Name] = append(calls[fn.Name.Name], callee.Name)
				case *ast.SelectorExpr:
					calls[fn.Name.Name] = append(calls[fn.Name.Name], callee.Sel.Name)
					found[fn.Name.Name] = found[fn.Name.Name] || assertion(callee)
				}
				return true
			})
		}
	}
	for more := true; more; {
		more = false
		for name, callees := range calls {
			if !found[name] && slices.ContainsFunc(callees, func(callee string) bool { return found[callee] }) {
				found[name], more = true, true
			}
		}
	}
	return found
}

func assertion(callee *ast.SelectorExpr) bool {
	var on string
	switch x := callee.X.(type) {
	case *ast.Ident:
		on = x.Name
	case *ast.SelectorExpr: // a testing.T in a field
		on = x.Sel.Name
	}
	switch callee.Sel.Name {
	case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
		return on == "t" || on == "tb"
	case "Equal", "NotEqual", "True", "False", "Nil", "NotNil", "NoError", "ErrorIs", "Contains", "Len", "Empty":
		return on == "require" || on == "assert"
	}
	return false
}

// TestNoZeroAssertionTests fails when the number of assertion-free Test*
// functions grows beyond the baseline. These tests pass regardless of behavior,
// giving false confidence.
func TestNoZeroAssertionTests(t *testing.T) {
	root := repoRoot(t)
	packages := map[string][]*ast.File{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			base := d.Name()
			if base == ".git" || base == "node_modules" || base == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if file, err := parser.ParseFile(fset, path, nil, 0); err == nil {
			packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], file)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	var examples []string
	count := 0
	for _, files := range packages {
		asserts := asserting(files)
		for _, file := range files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				// TestMain is package setup, not a test; it has nothing to assert.
				if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" || asserts[fn.Name.Name] {
					continue
				}
				count++
				rel, _ := filepath.Rel(root, fset.Position(fn.Pos()).Filename)
				examples = append(examples, rel+":"+fn.Name.Name)
			}
		}
	}
	slices.Sort(examples)

	if count > zeroAssertionBaseline {
		t.Errorf("zero-assertion test functions grew to %d (baseline %d); add assertions or update the baseline deliberately:\n%s",
			count, zeroAssertionBaseline, strings.Join(examples, "\n"))
	}
	t.Logf("zero-assertion test functions: %d (baseline %d)", count, zeroAssertionBaseline)
}
