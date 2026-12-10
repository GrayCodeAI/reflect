//go:build !cgo

package tool

// codeMatchAvailable reports whether structural CodeMatch runs at all in
// this build. Pure-Go (CGO_ENABLED=0) builds answer Go queries via go/ast,
// so Go CodeMatch tests run (not skip) there.
const codeMatchAvailable = true

// codeMatchFullAvailable reports whether the full tree-sitter grammars
// (python/typescript/tsx) are linked in. They are not in pure-Go builds, so
// tests needing them skip while Go tests exercise the go/ast engine.
const codeMatchFullAvailable = false
