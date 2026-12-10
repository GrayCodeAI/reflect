//go:build !cgo

package tool

import (
	"context"
	"fmt"
)

// CodeMatchAvailable reports whether tree-sitter grammars are linked into
// this binary. Release builds (CGO_ENABLED=0) report false, which gates
// CodeMatch out of the default tool catalog — see CodeMatchBackendStatus.
func CodeMatchAvailable() bool { return false }

// runCodeMatch is unavailable without cgo; the tool reports the
// limitation instead of pretending to search.
func runCodeMatch(ctx context.Context, root, pattern, language string, limit int) (string, error) {
	return "", fmt.Errorf("backend not configured: %s", codeMatchMissing)
}

type matchEngine struct{}

func newMatchEngine() *matchEngine { return &matchEngine{} }
