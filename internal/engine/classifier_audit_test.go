package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/securitylog"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// newClassifierAuditSession builds a real Session (so the constructor's
// SetClassifierAuditSink wiring is exercised) with its security log
// rooted in a temp dir.
func newClassifierAuditSession(t *testing.T) (*Session, string) {
	t.Helper()
	dir := t.TempDir()
	s := NewSessionWithClient(nil, "test", "test-model", "", tool.NewRegistry(), false)
	s.sec = &securityLog{dir: dir}
	return s, dir
}

func classifierLogEntries(t *testing.T, dir string) []securitylog.Event {
	t.Helper()
	entries, err := securitylog.Entries(dir)
	if err != nil {
		t.Fatalf("read security log: %v", err)
	}
	var out []securitylog.Event
	for _, e := range entries {
		if e.Type == "classifier_decision" {
			out = append(out, e)
		}
	}
	return out
}

// A classifier decision persists one hash-only classifier_decision entry
// to the session security log; the chain verifies and the raw secret in
// the tool args never appears in the entry.
func TestClassifierDecisionPersistsToSecurityLog(t *testing.T) {
	s, dir := newClassifierAuditSession(t)
	s.PermSvc().SetAutonomy(safety.AutonomySemi)
	fake := &fakeWireClassifier{verdict: safety.VerdictApprove}
	s.PermSvc().ConfigureClassifierAuto(fake, nil, false)

	const secret = "sk-live-SECRETVALUE123"
	args := map[string]interface{}{"command": "grep -rn " + secret + " internal/"}
	granted, msg := s.PermSvc().CheckTool(context.Background(), safety.ToolCallInfo{Name: "Bash", Args: args})
	if !granted {
		t.Fatalf("classifier-approved call denied: %s", msg)
	}

	// Ring buffer remains for /autonomy audit.
	if ring := s.PermSvc().ClassifierAuditRecent(5); len(ring) != 1 || ring[0].Verdict != "approve" {
		t.Fatalf("ring entries = %+v, want one approve entry", ring)
	}

	// Durable copy: exactly one verifiable entry with hash-only detail.
	if n, err := securitylog.Verify(dir); err != nil || n != 1 {
		t.Fatalf("securitylog.Verify = %d, %v; want 1 entry, intact chain", n, err)
	}
	entries := classifierLogEntries(t, dir)
	if len(entries) != 1 {
		t.Fatalf("classifier_decision entries = %d, want 1: %+v", len(entries), entries)
	}
	ev := entries[0]
	if ev.Tool != "Bash" || ev.Severity != securitylog.SeverityInfo {
		t.Fatalf("entry tool/severity = %q/%q, want Bash/info for approve", ev.Tool, ev.Severity)
	}
	for _, fragment := range []string{
		"verdict=approve",
		"reason=classifier_approved",
		"model=wire-model",
		"latency=",
		"args_hash=" + safety.ClassifierArgsHash("Bash", args),
	} {
		if !strings.Contains(ev.Detail, fragment) {
			t.Fatalf("entry detail %q missing %q", ev.Detail, fragment)
		}
	}
	raw, _ := json.Marshal(ev)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("security log entry leaked raw secret: %s", raw)
	}

	// A deny appends a second entry (warning severity), chain intact.
	fake.verdict = safety.VerdictDeny
	granted, _ = s.PermSvc().CheckTool(context.Background(), safety.ToolCallInfo{
		Name: "Bash", Args: map[string]interface{}{"command": "grep -rn other internal/"},
	})
	if granted {
		t.Fatal("classifier-denied call must be denied")
	}
	if n, err := securitylog.Verify(dir); err != nil || n != 2 {
		t.Fatalf("securitylog.Verify after deny = %d, %v; want 2 entries", n, err)
	}
	entries = classifierLogEntries(t, dir)
	if len(entries) != 2 || entries[1].Severity != securitylog.SeverityWarning ||
		!strings.Contains(entries[1].Detail, "verdict=deny") ||
		!strings.Contains(entries[1].Detail, "reason=classifier_denied") {
		t.Fatalf("second entry = %+v, want warning deny entry", entries)
	}
}

// Disabled classifier-auto writes nothing to the security log (and does
// not even open it).
func TestClassifierDecisionDisabledWritesNothing(t *testing.T) {
	s, dir := newClassifierAuditSession(t)
	s.PermSvc().SetAutonomy(safety.AutonomySemi)
	// No ConfigureClassifierAuto: classifier stage stays disabled.

	granted, _ := s.PermSvc().CheckTool(context.Background(), safety.ToolCallInfo{
		Name: "Bash", Args: map[string]interface{}{"command": "grep -rn pattern internal/"},
	})
	if granted {
		t.Fatal("unpromptable disabled-mode call must deny, not allow")
	}
	if entries := classifierLogEntries(t, dir); len(entries) != 0 {
		t.Fatalf("disabled mode wrote %d classifier entries, want 0: %+v", len(entries), entries)
	}
	if n, err := securitylog.Verify(dir); err != nil || n != 0 {
		t.Fatalf("securitylog.Verify (disabled) = %d, %v; want 0/empty", n, err)
	}
}

// Eval sessions skip persistence (mirroring recordUsageAudit), even
// though the classifier decision itself still happens.
func TestClassifierDecisionEvalSessionWritesNothing(t *testing.T) {
	s, dir := newClassifierAuditSession(t)
	s.evalStateDir = t.TempDir()
	s.PermSvc().SetAutonomy(safety.AutonomySemi)
	s.PermSvc().ConfigureClassifierAuto(&fakeWireClassifier{verdict: safety.VerdictApprove}, nil, false)

	granted, msg := s.PermSvc().CheckTool(context.Background(), safety.ToolCallInfo{
		Name: "Bash", Args: map[string]interface{}{"command": "grep -rn pattern internal/"},
	})
	if !granted {
		t.Fatalf("classifier-approved eval call denied: %s", msg)
	}
	if entries := classifierLogEntries(t, dir); len(entries) != 0 {
		t.Fatalf("eval session wrote %d classifier entries, want 0", len(entries))
	}
}

// The sink survives PermissionService.WithEngine (reinstalled on the new
// engine) and engine clones used for evaluation.
func TestPermissionService_ClassifierAuditSinkSurvivesWithEngine(t *testing.T) {
	svc := NewPermissionService(nil)
	var got []safety.ClassifierAuditEntry
	svc.SetClassifierAuditSink(func(e safety.ClassifierAuditEntry) { got = append(got, e) })
	svc.WithEngine(safety.NewPermissionEngine())
	svc.SetAutonomy(safety.AutonomySemi)
	svc.ConfigureClassifierAuto(&fakeWireClassifier{verdict: safety.VerdictApprove}, nil, false)

	granted, msg := svc.CheckTool(context.Background(), safety.ToolCallInfo{
		Name: "Bash", Args: map[string]interface{}{"command": "grep -rn pattern internal/"},
	})
	if !granted {
		t.Fatalf("classifier-approved call denied after WithEngine: %s", msg)
	}
	if len(got) != 1 || got[0].Verdict != "approve" || got[0].ModelID != "wire-model" {
		t.Fatalf("sink entries = %+v, want one wire-model approve", got)
	}

	// Explicit removal stops persistence without affecting decisions.
	svc.SetClassifierAuditSink(nil)
	granted, _ = svc.CheckTool(context.Background(), safety.ToolCallInfo{
		Name: "Bash", Args: map[string]interface{}{"command": "grep -rn pattern2 internal/"},
	})
	if !granted || len(got) != 1 {
		t.Fatalf("after sink removal granted=%v entries=%d, want true/1", granted, len(got))
	}
}
