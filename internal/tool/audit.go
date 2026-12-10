package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// AuditEntry records a file modification event.
type AuditEntry struct {
	Timestamp    time.Time `json:"timestamp"`
	Tool         string    `json:"tool"`
	Action       string    `json:"action"` // "create", "edit", "write", "delete"
	Path         string    `json:"path"`
	BackupRef    string    `json:"backup_ref,omitempty"`
	LinesChanged int       `json:"lines_changed,omitempty"`
	BytesWritten int       `json:"bytes_written,omitempty"`
}

// AuditLog tracks all file modifications for accountability. It is the
// user-visible record behind /audit ("what was modified, by which tool,
// how many bytes") — a different surface from hunkreview's shadow diffs
// (content review) and from the engine securitylog's tool_exec events
// (tool+session ids, no path/bytes); it deliberately does not duplicate
// either.
type AuditLog struct {
	mu sync.Mutex
	f  *os.File
	// path is the currently open daily file; day is its YYYY-MM-DD date.
	// An empty day marks a hand-constructed log (tests) whose file Record
	// must never rotate away.
	path string
	day  string
}

// Record logs a file modification event. It never fails the caller:
// marshal/write errors are dropped silently. When the open file's date
// has rolled over, Record first rotates to the new day's file; a failed
// rotation drops this one record and retries on the next.
func (a *AuditLog) Record(entry AuditEntry) {
	if a == nil || a.f == nil {
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.f == nil {
		return
	}
	if a.day != "" {
		if today := time.Now().Format("2006-01-02"); today != a.day {
			if err := a.rotateLocked(today); err != nil {
				return
			}
		}
	}

	entry.Timestamp = time.Now()
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	// Single Write of line+\n (the rotate path above funnels here too):
	// the engine shares one process-wide AuditLog (one mutex), but direct
	// OpenAuditLog callers can still hold a second handle to the same
	// daily file under a different mutex, so two Writes could interleave
	// across handles, merging lines that readers silently drop. One
	// O_APPEND Write is atomic-ish for small writes on POSIX (mirrors the
	// quota-history writer in internal/engine/usage_limits.go). Honest
	// limit: this does not fully serialize across processes for very large
	// writes or non-local filesystems; audit lines are small, bounded by
	// path length, so in practice they cannot interleave on a local fs.
	_, _ = a.f.Write(append(data, '\n'))
}

// rotateLocked switches the open file to today's daily audit file.
// Caller holds a.mu.
func (a *AuditLog) rotateLocked(today string) error {
	path := filepath.Join(filepath.Dir(a.path), today+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- path derived from AuditLog.path's own state-dir directory, not caller input
	if err != nil {
		return err
	}
	_ = f.Chmod(0o600)
	_ = a.f.Close()
	a.f, a.path, a.day = f, path, today
	return nil
}

// Close closes the audit log. Records after Close are no-ops.
func (a *AuditLog) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.f != nil {
		_ = a.f.Close()
		a.f = nil
	}
}

// FileAuditEnabled reports whether guarded file mutations are recorded
// (REFLECT_AUDIT_LOG=off spellings disable). Exported so the engine's
// process-wide shared handle can re-check the gate before returning the
// cached handle; OpenAuditLog applies the same predicate at open time.
func FileAuditEnabled() bool { return fileAuditEnabled() }

// fileAuditEnabled reports whether guarded file mutations are recorded.
// Default ON, following the repo's default-on env-bool convention (cf.
// REFLECT_SKILL_CURATOR): unset, empty, and unrecognised values enable;
// only REFLECT_AUDIT_LOG=0|false|no|off (case-insensitive) disables.
func fileAuditEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("REFLECT_AUDIT_LOG"))) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// OpenAuditLog opens today's audit file under the state dir
// (<StateDir>/audit/<YYYY-MM-DD>.jsonl — the same path TodayEntries
// reads) for appending, creating it 0600 inside a 0700 directory.
//
// When recording is disabled via REFLECT_AUDIT_LOG=off spellings it
// returns (nil, nil): callers treat a nil log as "no audit" and must
// never fail user work over audit availability. Growth stance: one
// small JSON line per guarded write, one file per day, append-only with
// no retention cap — old daily files are safe to delete by hand, and
// REFLECT_AUDIT_LOG=off stops recording entirely.
func OpenAuditLog() (*AuditLog, error) {
	if !fileAuditEnabled() {
		return nil, nil
	}
	dir := filepath.Join(storage.StateDir(), "audit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create audit log dir: %w", err)
	}
	today := time.Now().Format("2006-01-02")
	path := filepath.Join(dir, today+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- path derived from storage.StateDir(), not caller input
	if err != nil {
		return nil, fmt.Errorf("open audit log: %w", err)
	}
	_ = f.Chmod(0o600)
	return &AuditLog{f: f, path: path, day: today}, nil
}

// recordFileAudit appends one entry for a completed file mutation when
// the ToolContext carries an AuditLog. It is the single recording helper
// for the mutation-hook surface (writeGuardedFile, the Write tool's
// rename, Patch deletes); unwired contexts (nil ToolContext or nil
// AuditLog) are silently skipped, and recording failures never fail the
// mutation. Only schema-supported fields are set: Tool, Action, Path,
// BytesWritten.
func recordFileAudit(ctx context.Context, path, action string, bytesWritten int) {
	if ctx == nil {
		return
	}
	tc := GetToolContext(ctx)
	if tc == nil || tc.AuditLog == nil {
		return
	}
	toolName := tc.AuditToolName
	if toolName == "" {
		toolName = "unknown"
	}
	tc.AuditLog.Record(AuditEntry{
		Tool:         toolName,
		Action:       action,
		Path:         path,
		BytesWritten: bytesWritten,
	})
}

// TodayEntries reads today's audit entries.
func TodayEntries() ([]AuditEntry, error) {
	today := time.Now().Format("2006-01-02")
	path := filepath.Join(storage.StateDir(), "audit", today+".jsonl")

	data, err := os.ReadFile(path) // #nosec G304 -- path provided by caller via tool/task parameters, inherent to this dev CLI's file operations
	if err != nil {
		return nil, err
	}

	var entries []AuditEntry
	for _, line := range splitByNewline(data) {
		if len(line) == 0 {
			continue
		}
		var entry AuditEntry
		if json.Unmarshal(line, &entry) == nil {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

// FormatAuditSummary produces a human-readable summary of today's modifications.
func FormatAuditSummary() string {
	entries, err := TodayEntries()
	if err != nil || len(entries) == 0 {
		return "No file modifications recorded today."
	}

	var result string
	result = fmt.Sprintf("File modifications today (%d total):\n", len(entries))
	for _, e := range entries {
		ts := e.Timestamp.Format("15:04:05")
		result += fmt.Sprintf("  [%s] %s %s %s", ts, e.Tool, e.Action, e.Path)
		if e.LinesChanged > 0 {
			result += fmt.Sprintf(" (%d lines)", e.LinesChanged)
		}
		if e.BytesWritten > 0 {
			result += fmt.Sprintf(" (%d bytes)", e.BytesWritten)
		}
		result += "\n"
	}
	return result
}

func splitByNewline(data []byte) [][]byte {
	var lines [][]byte
	start := 0
	for i, b := range data {
		if b == '\n' {
			if i > start {
				lines = append(lines, data[start:i])
			}
			start = i + 1
		}
	}
	if start < len(data) {
		lines = append(lines, data[start:])
	}
	return lines
}
