package lsp

import (
	"path/filepath"
	"sync"
)

// sharedManagers is the process-wide cache behind
// SharedManagerFromProject: one LSPManager (one reaper goroutine, one
// set of lazily spawned language-server clients) per distinct project
// directory for the life of the process.
//
// Why sharing is the fix: registry construction is per-session (the
// daemon builds a fresh registry per request) and every activation used
// to call NewManagerFromProject, spawning a reaper goroutine/ticker
// that nothing ever stopped (Close has no production lifecycle to hook
// into — registries are discarded per session). Sharing at this layer
// keeps registries independent while the manager underneath is built
// once. LSPManager is a mutex-guarded pool with deduplicated client
// initialization, already safe for concurrent Execute calls.
var sharedManagers = struct {
	sync.Mutex
	byDir map[string]*LSPManager
}{byDir: make(map[string]*LSPManager)}

// SharedManagerFromProject returns the process-wide shared LSPManager
// for projectDir, lazily building it (and its single reaper goroutine)
// on first use. Repeated calls with the same directory return the
// identical pointer; directories are keyed by lexically cleaned
// absolute path, so ".", "dir/", and an absolute spelling of the same
// directory share one manager. Symlinked spellings of one directory
// are distinct keys (no symlink resolution — the load only reads
// config, which resolves identically either way).
//
// The cache is intentionally unbounded by eviction: entries live for
// the process lifetime, like the format-on-edit hook's managers before
// this helper existed. A daemon serves a small set of workspace roots,
// and format-hook directories are bounded by the set of dirs actually
// edited, so growth is one small entry (plus its reaper) per distinct
// directory ever used. Evicting would not bound goroutines anyway —
// tool structs retain the manager pointer, so a dropped cache entry
// whose manager is still referenced would keep its reaper alive while
// losing sharing; and closing an evicted manager would break live
// registries still holding it. Real eviction needs a refcounted
// manager lifecycle, which is out of scope.
//
// Consequence: LSP config for a directory is loaded once per process;
// a config change takes effect on restart.
func SharedManagerFromProject(projectDir string) *LSPManager {
	key := sharedManagerKey(projectDir)
	// Construction (config load + reaper spawn) happens under the lock
	// on a miss only, so concurrent first calls for one directory
	// build exactly one manager — no discarded losers leaking reapers.
	sharedManagers.Lock()
	defer sharedManagers.Unlock()
	if m, ok := sharedManagers.byDir[key]; ok {
		return m
	}
	m := NewManagerFromProject(key)
	sharedManagers.byDir[key] = m
	return m
}

func sharedManagerKey(dir string) string {
	if dir == "" {
		return ""
	}
	clean := filepath.Clean(dir)
	if abs, err := filepath.Abs(clean); err == nil {
		return abs
	}
	return clean
}
