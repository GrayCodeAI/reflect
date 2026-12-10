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
