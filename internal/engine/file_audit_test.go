package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

// resetSharedFileAuditForTest clears the process-wide shared audit
// handle so a test that switches REFLECT_STATE_DIR opens against its own
// temp dir instead of a previous test's (the shared handle binds to the
// state dir resolved at first open). Registered cleanup closes the fd so
// no handle leaks into later tests.
func resetSharedFileAuditForTest(t *testing.T) {
	t.Helper()
	reset := func() {
		sharedFileAuditMu.Lock()
		defer sharedFileAuditMu.Unlock()
		if sharedFileAuditLog != nil {
			sharedFileAuditLog.Close()
		}
		sharedFileAuditLog = nil
		sharedFileAuditTried = false
	}
	reset()
	t.Cleanup(reset)
}

// delegatingWriteTool executes through the real Write tool so engine
// tests exercise the ToolContext ToolService wires at execution time.
type delegatingWriteTool struct{}

func (delegatingWriteTool) Name() string        { return "Write" }
func (delegatingWriteTool) Description() string { return "test write delegating to FileWriteTool" }
func (delegatingWriteTool) Parameters() map[string]interface{} {
	return map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
}

func (delegatingWriteTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	return tool.FileWriteTool{}.Execute(ctx, input)
}

func TestToolServiceExecuteOneWiresFileAuditLog(t *testing.T) {
	resetSharedFileAuditForTest(t)
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	t.Setenv("REFLECT_AUDIT_LOG", "")

	workDir := t.TempDir()
	sess := NewSession("test", "test", "system", tool.NewRegistry(delegatingWriteTool{}))
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	sess.Tools().SetWorkingDir(workDir)

	target := filepath.Join(workDir, "out.go")
	ch := make(chan StreamEvent, 4)
	result := sess.Tools().ExecuteOne(context.Background(), types.ToolCall{
		ID:        "w1",
		Name:      "Write",
		Arguments: map[string]interface{}{"path": target, "content": "package x\n"},
	}, nil, ch, 0, "test")
	if result.isErr {
		t.Fatalf("ExecuteOne Write failed: %s (err=%v)", result.output, result.err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "package x\n" {
		t.Fatalf("written file = %q err=%v", data, err)
	}

	entries, err := tool.TodayEntries()
	if err != nil {
		t.Fatalf("TodayEntries: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1 (%+v)", len(entries), entries)
	}
	e := entries[0]
	if e.Tool != "Write" || e.Action != "create" || e.Path != target || e.BytesWritten != len("package x\n") {
		t.Fatalf("entry = %+v, want Write/create/%s/%d", e, target, len("package x\n"))
	}
	if summary := tool.FormatAuditSummary(); summary == "" || !strings.Contains(summary, target) {
		t.Fatalf("/audit summary missing wired entry:\n%s", summary)
	}
}

func TestToolServiceEnsureFileAuditLogLazyAndDisabled(t *testing.T) {
	resetSharedFileAuditForTest(t)
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	t.Setenv("REFLECT_AUDIT_LOG", "")

	s := NewToolService(nil)
	first := s.ensureFileAuditLog()
	if first == nil {
		t.Fatal("ensureFileAuditLog returned nil with recording enabled")
	}
	if again := s.ensureFileAuditLog(); again != first {
		t.Fatal("ensureFileAuditLog must open once and reuse the handle")
	}
	today := time.Now().Format("2006-01-02")
	auditPath := filepath.Join(stateDir, "audit", today+".jsonl")
	if _, err := os.Stat(auditPath); err != nil {
		t.Fatalf("audit file missing at %s: %v", auditPath, err)
	}

	// Disabled via env: fresh service gets nil, filesystems untouched.
	disabledDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", disabledDir)
	t.Setenv("REFLECT_AUDIT_LOG", "off")
	s2 := NewToolService(nil)
	if got := s2.ensureFileAuditLog(); got != nil {
		t.Fatalf("disabled ensureFileAuditLog = %v, want nil", got)
	}
	if _, err := os.Stat(filepath.Join(disabledDir, "audit")); !os.IsNotExist(err) {
		t.Fatalf("disabled audit must not create the audit dir (stat err=%v)", err)
	}
}

// Evaluation sessions suppress file-audit recording entirely: trial
// writes must never touch the caller's state dir (the open creates
// <StateDir>/audit on first use).
func TestEvaluationSessionSuppressesFileAudit(t *testing.T) {
	resetSharedFileAuditForTest(t)
	callerState := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", callerState)
	t.Setenv("REFLECT_AUDIT_LOG", "")

	workDir := t.TempDir()
	trialState := t.TempDir()
	sess := NewEvaluationSession(NewMockClientForTest(), "eval", "mock", "system",
		tool.NewRegistry(delegatingWriteTool{}), workDir, trialState, 0)
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	target := filepath.Join(workDir, "out.go")
	ch := make(chan StreamEvent, 4)
	result := sess.Tools().ExecuteOne(context.Background(), types.ToolCall{
		ID:        "w1",
		Name:      "Write",
		Arguments: map[string]interface{}{"path": target, "content": "package x\n"},
	}, nil, ch, 0, "test")
	if result.isErr {
		t.Fatalf("ExecuteOne Write failed: %s (err=%v)", result.output, result.err)
	}
	if got := sess.Tools().ensureFileAuditLog(); got != nil {
		t.Fatalf("evaluation session file audit = %v, want nil", got)
	}
	if _, err := os.Stat(filepath.Join(callerState, "audit")); !os.IsNotExist(err) {
		t.Fatalf("evaluation session must not create caller-state audit dir (stat err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(trialState, "audit")); !os.IsNotExist(err) {
		t.Fatalf("evaluation session must not create trial-state audit dir either (stat err=%v)", err)
	}
}

// One process-wide handle: two ToolServices share the same pointer, a
// shared handle opened by a non-eval service must not leak into an eval
// session, and REFLECT_AUDIT_LOG=off still gates after the handle exists.
func TestSharedFileAuditHandleAcrossServices(t *testing.T) {
	resetSharedFileAuditForTest(t)
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	t.Setenv("REFLECT_AUDIT_LOG", "")

	s1 := NewToolService(nil)
	s2 := NewToolService(nil)
	first := s1.ensureFileAuditLog()
	if first == nil {
		t.Fatal("ensureFileAuditLog returned nil with recording enabled")
	}
	if second := s2.ensureFileAuditLog(); second != first {
		t.Fatal("two ToolServices must share the one process-wide audit handle")
	}
	second := s2.ensureFileAuditLog()
	second.Record(tool.AuditEntry{Tool: "Write", Action: "create", Path: "/tmp/via-s2", BytesWritten: 3})
	entries, err := tool.TodayEntries()
	if err != nil {
		t.Fatalf("TodayEntries: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "/tmp/via-s2" {
		t.Fatalf("shared-handle record entries = %+v, want one /tmp/via-s2 entry", entries)
	}

	// Suppressed (eval) service gets nil even though the shared handle is
	// already open, and creates no audit dir anywhere.
	trialState := t.TempDir()
	evalSess := NewEvaluationSession(NewMockClientForTest(), "eval", "mock", "system",
		tool.NewRegistry(delegatingWriteTool{}), t.TempDir(), trialState, 0)
	if got := evalSess.Tools().ensureFileAuditLog(); got != nil {
		t.Fatalf("eval service must not inherit the shared handle, got %v", got)
	}

	// Env-off gates after the handle exists; re-enabling returns it again.
	t.Setenv("REFLECT_AUDIT_LOG", "off")
	if got := s1.ensureFileAuditLog(); got != nil {
		t.Fatalf("REFLECT_AUDIT_LOG=off must yield nil even with shared handle open, got %v", got)
	}
	t.Setenv("REFLECT_AUDIT_LOG", "")
	if got := s1.ensureFileAuditLog(); got != first {
		t.Fatal("re-enabled ensure must return the same shared handle")
	}
}
