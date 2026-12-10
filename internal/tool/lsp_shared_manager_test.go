package tool

import (
	"testing"

	"github.com/GrayCodeAI/reflect/internal/lsp"
)

// The format hook must resolve to the same process-wide shared manager
// the registries use (per directory), not a private per-hook cache.
func TestLSPManagerForDirIsSharedManager(t *testing.T) {
	dir := t.TempDir()
	if got, want := lspManagerForDir(dir), lsp.SharedManagerFromProject(dir); got != want {
		t.Fatalf("lspManagerForDir(%q) = %p, want shared manager %p", dir, got, want)
	}
}
