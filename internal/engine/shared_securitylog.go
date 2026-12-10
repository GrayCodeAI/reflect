package engine

import (
	"path/filepath"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/securitylog"
)

// Process-wide shared securitylog handle (improve8 batch B, mirroring
// improve7-B's shared file-audit handle). There is at most one open
// engine securitylog per process, not one per Session / pending-approval
// store: no Session/store Close lifecycle exists to hang a per-owner
// close on, and hosts like the daemon mint a fresh session per request,
// which would otherwise leak one fd per recording session/store until
// GC. The retained handle closes on dir switch or at process exit —
// no Close lifecycle is invented, the same stance as the shared
// file-audit handle.
//
// The cache is single-entry keyed by resolved dir, deliberately not a
// per-dir map: eval trial dirs are unique per trial, so a map would
// accumulate one fd per trial in a long-lived eval process. A switch
// opens the new dir first and only then closes the previous handle, so
// a failed open keeps the previous handle usable (and is retried on the
// next append). When dirs interleave (e.g. concurrent eval trials) the
// cache reopens per switch — churn, never wrong-dir writes: each append
// is resolved and appended under the cache lock, and securitylog.Append
// reloads/validates the chain per call, so reopening continues the
// chain with no gaps.
//
// Sharing is safe under concurrency: securitylog.Log.Append takes the
// log's own mutex, then the inter-process flock, then reloads the chain
// (securitylog.go Append), and Close takes the same Log mutex. Engine
// appends additionally hold sharedSecLogMu across lookup+Append so a
// dir switch can never close a handle an in-flight append is using.
// Lock order everywhere: sharedSecLogMu -> Log.mu -> flock.
var (
	sharedSecLogMu  sync.Mutex
	sharedSecLogDir string
	sharedSecLog    *securitylog.Log
)

// resolveSecurityLogDir normalizes a cache key: "" means the default
// securitylog dir (the historical security_events.go fallback), and any
// other dir is made absolute (filepath.Abs also Cleans), so spellings
// like "a/./b" and "a/x/../b" share one entry.
func resolveSecurityLogDir(dir string) string {
	if dir == "" {
		return securitylog.DefaultDir()
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return filepath.Clean(dir)
}

// sharedSecurityLog returns the process-wide handle for dir, opening it
// on first use and closing the previously cached handle if the dir
// changed. The returned handle may be closed by a later switch to a
// different dir, so callers must not retain it across appends; engine
// appends go through appendSharedSecurityLog instead. This wrapper
// exists for tests and inspection.
func sharedSecurityLog(dir string) (*securitylog.Log, error) {
	sharedSecLogMu.Lock()
	defer sharedSecLogMu.Unlock()
	return sharedSecurityLogLocked(dir)
}

// sharedSecurityLogLocked requires sharedSecLogMu to be held.
func sharedSecurityLogLocked(dir string) (*securitylog.Log, error) {
	resolved := resolveSecurityLogDir(dir)
	if sharedSecLog != nil && sharedSecLogDir == resolved {
		return sharedSecLog, nil
	}
	l, err := securitylog.New(resolved)
	if err != nil {
		return nil, err
	}
	old := sharedSecLog
	sharedSecLog = l
	sharedSecLogDir = resolved
	if old != nil {
		_ = old.Close()
	}
	return l, nil
}

// appendSharedSecurityLog appends one event to the shared handle for
// dir, holding the cache lock across lookup and Append so a concurrent
// dir switch cannot close the handle mid-append.
func appendSharedSecurityLog(dir string, severity securitylog.EventSeverity, eventType, detail, tool, sessionID string) (securitylog.Event, error) {
	sharedSecLogMu.Lock()
	defer sharedSecLogMu.Unlock()
	l, err := sharedSecurityLogLocked(dir)
	if err != nil {
		return securitylog.Event{}, err
	}
	return l.Append(severity, eventType, detail, tool, sessionID)
}
