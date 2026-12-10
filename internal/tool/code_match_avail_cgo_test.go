//go:build cgo

package tool

// codeMatchAvailable reports whether structural CodeMatch runs at all in
// this build.
const codeMatchAvailable = true

// codeMatchFullAvailable reports whether the full tree-sitter grammars
// (python/typescript/tsx) are linked in. In cgo builds they are.
const codeMatchFullAvailable = true
