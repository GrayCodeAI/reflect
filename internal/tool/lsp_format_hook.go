package tool

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/lsp"
)

// lspFormatAfterEditTimeout bounds a single format-after-edit attempt so a
// slow or hung language server can never stall a write indefinitely.
const lspFormatAfterEditTimeout = 15 * time.Second

// lspFormatFile formats path in place and reports whether it changed. It is
// a package variable so tests can substitute a fake without a language
// server. The default implementation keeps one lazily-created LSP manager
// per directory for the process lifetime (idle clients are reaped by the
// manager itself).
var lspFormatFile = func(ctx context.Context, path string) (bool, error) {
	dir := filepath.Dir(path)
	mgr := lspManagerForDir(dir)
	return mgr.FormatFile(ctx, path)
}

var lspManagersByDir sync.Map // map[string]*lsp.LSPManager

func lspManagerForDir(dir string) *lsp.LSPManager {
	if v, ok := lspManagersByDir.Load(dir); ok {
		if mgr, ok := v.(*lsp.LSPManager); ok {
			return mgr
		}
	}
	mgr := lsp.NewManagerFromProject(dir)
	actual, _ := lspManagersByDir.LoadOrStore(dir, mgr)
	if existing, ok := actual.(*lsp.LSPManager); ok {
		return existing
	}
	return mgr
}

// postWriteLSPFormat runs format-after-edit when REFLECT_LSP_FORMAT_ON_EDIT
// enables it (off by default) and returns a note to append to a successful
// write/edit result. When disabled it returns "" without touching the file.
// Failures are surfaced as a warning note only — the write itself already
// succeeded and must not be reported as failed.
func postWriteLSPFormat(ctx context.Context, path string) string {
	if !lsp.FormatOnEditEnabled(os.Getenv) {
		return ""
	}
	fctx, cancel := context.WithTimeout(ctx, lspFormatAfterEditTimeout)
	defer cancel()
	changed, err := lspFormatFile(fctx, path)
	if err != nil {
		return fmt.Sprintf("\n\nLSP format-on-edit warning (%s): %v", path, err)
	}
	if changed {
		return fmt.Sprintf("\n\nLSP formatting applied to %s.", path)
	}
	return ""
}
