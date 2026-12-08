// interface_extract.go returns just the exported API
// surface of a Go file (function signatures, type declarations, constants)
// with bodies stripped, for use in prompt contexts where body text is
// unaffordable. The output is roughly an order of magnitude smaller than
// the source it summarises.
package repomap

// InterfaceExtraction shows only exported signatures (no bodies).
// Uses ~100 tokens per file vs ~500+ for full content.
type InterfaceExtraction struct {
	Functions []string // "func Name(args) returns"
	Types     []string // "type Name struct/interface"
	Constants []string // "const Name = ..."
	Package   string
}
