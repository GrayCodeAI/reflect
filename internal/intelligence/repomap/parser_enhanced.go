// parser_enhanced.go wraps the standard-library go/parser
// and go/ast packages to extract symbols, methods, embedded types, and
// interface satisfaction from Go source. It replaces the legacy regex path
// for Go without requiring CGO or a tree-sitter binary.
package repomap

// EnhancedGoParser uses go/ast for accurate Go symbol extraction.
// Replaces regex-based parsing for Go files with zero-CGO AST parsing.
// This covers what tree-sitter would give us: method receivers, nested types,
// interface methods, embedded fields — without requiring CGO.
type EnhancedGoParser struct{}

// EnhancedSymbol represents a richly-extracted code symbol with references.
type EnhancedSymbol struct {
	Name       string
	Kind       string // function, method, type, interface, struct, field, variable, interface_method
	Line       int
	File       string
	Exported   bool
	References []string // symbols this one references
}
