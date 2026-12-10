package engine

import (
	"log/slog"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/securitylog"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// securityLog is the session's tamper-evident event log handle. The
// underlying *securitylog.Log is the process-wide shared handle cached
// in shared_securitylog.go (opened lazily through
// appendSharedSecurityLog, so sessions that never deny an action do not
// touch the filesystem); this struct carries only the session's dir
// ("" = DefaultDir, or the eval trial dir) and the warn-once flag. An
// append failure drops the event with a single warning.
type securityLog struct {
	mu   sync.Mutex
	warn bool
	dir  string
}

// record appends an event through the shared securitylog handle for
// sl.dir.
func (sl *securityLog) record(severity securitylog.EventSeverity, eventType, detail, tool, sessionID string) {
	if sl == nil {
		return
	}
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if _, err := appendSharedSecurityLog(sl.dir, severity, eventType, detail, tool, sessionID); err != nil {
		if !sl.warn {
			sl.warn = true
			slog.Warn("security event log unavailable; events will be dropped", "error", err)
		}
	}
}

// recordSecurityDenial records a permission or approval denial to the
// tamper-evident security event log.
func (s *Session) recordSecurityDenial(tc types.ToolCall, stage string, reason string) {
	if s == nil {
		return
	}
	s.secLog().record(securitylog.SeverityWarning, "denied", reason, tc.Name, s.executionGraphSessionID())
}

// secLog returns the session's security event log, creating it on first use.
func (s *Session) secLog() *securityLog {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sec == nil {
		s.sec = &securityLog{}
	}
	return s.sec
}
