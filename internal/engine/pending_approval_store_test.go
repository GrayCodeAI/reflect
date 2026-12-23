package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/session"
)

// pendingApprovalHarness builds PermissionServices backed by file stores in
// temp dirs, simulating process restarts by constructing fresh services
// (and fresh store instances) over the same directories.
type pendingApprovalHarness struct {
	dir      string
	chainDir string
	sid      string
}

func newPendingApprovalHarness(t *testing.T) *pendingApprovalHarness {
	t.Helper()
	root := t.TempDir()
	return &pendingApprovalHarness{
		dir:      filepath.Join(root, "sessions"),
		chainDir: filepath.Join(root, "securitylog"),
		sid:      "test-session-approval",
	}
}

func (h *pendingApprovalHarness) service(t *testing.T, promptFn func(safety.PermissionRequest)) *PermissionService {
	t.Helper()
	store := NewFilePendingApprovalStore(h.dir)
	store.ChainDir = h.chainDir
	svc := NewPermissionService(nil)
	svc.SetPendingApprovalStore(store, func() string { return h.sid })
	if promptFn != nil {
		svc.SetPermissionFn(promptFn)
	}
	return svc
}

func approvePrompt(allowed bool) func(safety.PermissionRequest) {
	return func(req safety.PermissionRequest) {
		select {
		case req.Response <- allowed:
		default:
		}
	}
}

func bashCall(id, cmd string) safety.ToolCallInfo {
	return safety.ToolCallInfo{Name: "Bash", ID: id, Args: map[string]interface{}{"command": cmd}}
}

// TestPendingApprovalSerializeRestartResume is the core P1-2 flow: approve
// in "process 1", restart (fresh service+store over the same dirs), and
// the resumed identical call is honored WITHOUT a second prompt.
func TestPendingApprovalSerializeRestartResume(t *testing.T) {
	h := newPendingApprovalHarness(t)

	svc1 := h.service(t, approvePrompt(true))
	granted, msg := svc1.CheckTool(context.Background(), bashCall("call-1", "git status"))
	if !granted {
		t.Fatalf("first call not granted: %s", msg)
	}

	// The approval must be persisted (approved, chain-bound) so a crash
	// between approval and execution does not lose it.
	recs, err := svc1.PendingApprovals()
	if err != nil || len(recs) != 1 {
		t.Fatalf("persisted records = %v, err=%v", recs, err)
	}
	if recs[0].Status != safety.ApprovalStatusApproved {
		t.Fatalf("persisted status = %s, want approved", recs[0].Status)
	}
	if recs[0].ChainHash == "" || recs[0].ChainSeq == 0 {
		t.Fatal("approved record was not bound to the securitylog chain")
	}

	// "Restart": fresh service + store, prompt fn that must never fire.
	prompted := false
	svc2 := h.service(t, func(req safety.PermissionRequest) {
		prompted = true
		select {
		case req.Response <- false:
		default:
		}
	})
	granted, msg = svc2.CheckTool(context.Background(), bashCall("call-1", "git status"))
	if !granted {
		t.Fatalf("resumed call not honored: %s", msg)
	}
	if prompted {
		t.Fatal("resumed call re-prompted despite a valid persisted approval")
	}

	// ResumePendingApproval (host API) agrees.
	honored, _, reason := svc2.ResumePendingApproval("call-1", map[string]interface{}{"command": "git status"})
	if !honored {
		t.Fatalf("ResumePendingApproval = false (%s)", reason)
	}
}

// Tampered args after restart must re-prompt (fail-closed), never honor.
func TestPendingApprovalTamperedArgsRepromptsAfterRestart(t *testing.T) {
	h := newPendingApprovalHarness(t)
	svc1 := h.service(t, approvePrompt(true))
	if granted, _ := svc1.CheckTool(context.Background(), bashCall("call-1", "git status")); !granted {
		t.Fatal("setup approval failed")
	}

	prompted := false
	svc2 := h.service(t, func(req safety.PermissionRequest) {
		prompted = true
		select {
		case req.Response <- false:
		default:
		}
	})
	granted, _ := svc2.CheckTool(context.Background(), bashCall("call-1", "git diff"))
	if granted {
		t.Fatal("tampered-args call was honored without re-prompt approval")
	}
	if !prompted {
		t.Fatal("tampered-args call did not re-prompt")
	}
}

// A policy change after approval must re-prompt on resume. (Integration:
// the original test changed AutonomyBasic, which #1 permission-collapse
// aliases to AutonomyManual — the default here — so the fingerprint no
// longer changed. Changing the never-allow set changes PolicyVersion
// while keeping Manual mode prompting for git status.)
func TestPendingApprovalPolicyVersionMismatchReprompts(t *testing.T) {
	h := newPendingApprovalHarness(t)
	svc1 := h.service(t, approvePrompt(true))
	if granted, _ := svc1.CheckTool(context.Background(), bashCall("call-1", "git status")); !granted {
		t.Fatal("setup approval failed")
	}

	prompted := false
	svc2 := h.service(t, func(req safety.PermissionRequest) {
		prompted = true
		select {
		case req.Response <- true:
		default:
		}
	})
	svc2.SetNeverAllow([]string{"Bash(rm -rf *)"}) // changes policy fingerprint; does not match git status
	granted, _ := svc2.CheckTool(context.Background(), bashCall("call-1", "git status"))
	if !prompted {
		t.Fatal("policy-mismatched call did not re-prompt")
	}
	if !granted {
		t.Fatal("re-prompt approval should have granted")
	}
}

// An expired persisted approval must re-prompt on resume.
func TestPendingApprovalExpiredReprompts(t *testing.T) {
	h := newPendingApprovalHarness(t)
	store := NewFilePendingApprovalStore(h.dir)
	store.ChainDir = h.chainDir
	pe := safety.NewPermissionEngine()
	rec := pe.NewPendingApproval(bashCall("call-9", "git status"), time.Now().Add(-time.Hour))
	rec = rec.WithStatus(safety.ApprovalStatusApproved, time.Now())
	// WithStatus keeps the original (past) expiry from creation.
	if err := store.Save(h.sid, rec); err != nil {
		t.Fatal(err)
	}

	prompted := false
	svc := h.service(t, func(req safety.PermissionRequest) {
		prompted = true
		select {
		case req.Response <- true:
		default:
		}
	})
	granted, _ := svc.CheckTool(context.Background(), bashCall("call-9", "git status"))
	if !prompted {
		t.Fatal("expired approval did not re-prompt")
	}
	if !granted {
		t.Fatal("re-prompt approval should have granted")
	}
}

// Editing the stored record on disk (tamper-evidence) must be detected.
func TestPendingApprovalTamperedRecordFileReprompts(t *testing.T) {
	h := newPendingApprovalHarness(t)
	svc1 := h.service(t, approvePrompt(true))
	if granted, _ := svc1.CheckTool(context.Background(), bashCall("call-1", "git status")); !granted {
		t.Fatal("setup approval failed")
	}

	path := filepath.Join(h.dir, h.sid+session.PendingApprovalsSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the stored tool name: the record hash no longer matches
	// the canonical record, which is exactly the tamper-evidence check.
	tampered := strings.Replace(string(data), `"tool_name":"Bash"`, `"tool_name":"BashX"`, 1)
	if tampered == string(data) {
		t.Fatalf("test setup: replacement did not change file:\n%s", data)
	}
	if err := os.WriteFile(path, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}

	prompted := false
	svc2 := h.service(t, func(req safety.PermissionRequest) {
		prompted = true
		select {
		case req.Response <- false:
		default:
		}
	})
	granted, _ := svc2.CheckTool(context.Background(), bashCall("call-1", "git status"))
	if granted {
		t.Fatal("tampered record was honored")
	}
	if !prompted {
		t.Fatal("tampered record did not re-prompt")
	}
}

func TestPendingApprovalRejectAllClearsStore(t *testing.T) {
	h := newPendingApprovalHarness(t)
	svc := h.service(t, approvePrompt(true))
	for _, id := range []string{"call-1", "call-2"} {
		if granted, _ := svc.CheckTool(context.Background(), bashCall(id, "git status")); !granted {
			t.Fatalf("setup approval %s failed", id)
		}
	}
	n, err := svc.RejectAllPendingApprovals()
	if err != nil || n != 2 {
		t.Fatalf("reject-all = %d, err=%v; want 2", n, err)
	}
	recs, err := svc.PendingApprovals()
	if err != nil || len(recs) != 0 {
		t.Fatalf("records after reject-all = %v err=%v", recs, err)
	}
	// And a previously approved call must prompt again now.
	prompted := false
	svc.SetPermissionFn(func(req safety.PermissionRequest) {
		prompted = true
		select {
		case req.Response <- true:
		default:
		}
	})
	if granted, _ := svc.CheckTool(context.Background(), bashCall("call-1", "git status")); !prompted || !granted {
		t.Fatalf("post-reject-all call prompted=%v granted=%v", prompted, granted)
	}
}

func TestPendingApprovalConsumedAfterExecution(t *testing.T) {
	h := newPendingApprovalHarness(t)
	svc := h.service(t, approvePrompt(true))
	if granted, _ := svc.CheckTool(context.Background(), bashCall("call-1", "git status")); !granted {
		t.Fatal("setup approval failed")
	}
	svc.ConsumePendingApproval("call-1")
	if honored, _, _ := svc.ResumePendingApproval("call-1", map[string]interface{}{"command": "git status"}); honored {
		t.Fatal("consumed approval was honored on replay")
	}
}

// Without a configured store the historical prompt behavior is unchanged:
// approval works in-process and nothing is persisted.
func TestPendingApprovalNoStorePreservesBehavior(t *testing.T) {
	svc := NewPermissionService(nil)
	svc.SetPermissionFn(approvePrompt(true))
	granted, msg := svc.CheckTool(context.Background(), bashCall("call-1", "git status"))
	if !granted {
		t.Fatalf("no-store approval failed: %s", msg)
	}
	recs, err := svc.PendingApprovals()
	if err != nil || len(recs) != 0 {
		t.Fatalf("no-store records = %v err=%v", recs, err)
	}
}

// seedPendingApproval persists one record (in the given status) directly
// through a store over the harness dirs, simulating a prompt whose
// decision never landed (e.g. crash while the prompt was up).
func (h *pendingApprovalHarness) seedPendingApproval(t *testing.T, id, status string, created time.Time) {
	t.Helper()
	store := NewFilePendingApprovalStore(h.dir)
	store.ChainDir = h.chainDir
	pe := safety.NewPermissionEngine()
	rec := pe.NewPendingApproval(bashCall(id, "git status"), created)
	if status == string(safety.ApprovalStatusApproved) {
		rec = rec.WithStatus(safety.ApprovalStatusApproved, created)
	}
	if err := store.Save(h.sid, rec); err != nil {
		t.Fatal(err)
	}
}

// Approving a still-pending persisted record (the /approvals approve flow)
// records the decision; honoring at replay still goes through
// ResumePendingApproval, which honors the exact args and re-prompts on
// tampered args.
func TestApprovePendingApprovalPendingThenResumeRevalidatesArgs(t *testing.T) {
	h := newPendingApprovalHarness(t)
	h.seedPendingApproval(t, "call-1", string(safety.ApprovalStatusPending), time.Now().UTC())

	svc := h.service(t, nil)
	rec, reason, err := svc.ApprovePendingApproval("call-1", nil)
	if err != nil || reason != "" {
		t.Fatalf("approve pending = reason %q err %v", reason, err)
	}
	if rec.Status != safety.ApprovalStatusApproved {
		t.Fatalf("approved record status = %s, want approved", rec.Status)
	}
	if honored, _, reason := svc.ResumePendingApproval("call-1", map[string]interface{}{"command": "git status"}); !honored {
		t.Fatalf("exact-args resume not honored after approve (%s)", reason)
	}
	if honored, _, reason := svc.ResumePendingApproval("call-1", map[string]interface{}{"command": "git diff"}); honored || !strings.Contains(reason, "tool args changed") {
		t.Fatalf("tampered-args resume honored=%v reason=%q, want re-prompt", honored, reason)
	}
}

// When the caller presents args, approve verifies them through the
// ResumePendingApproval path: tampered args refuse and delete the record.
func TestApprovePendingApprovalTamperedArgsRefusesAndDeletes(t *testing.T) {
	h := newPendingApprovalHarness(t)
	h.seedPendingApproval(t, "call-1", string(safety.ApprovalStatusPending), time.Now().UTC())

	svc := h.service(t, nil)
	_, reason, err := svc.ApprovePendingApproval("call-1", map[string]interface{}{"command": "git diff"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "tool args changed since approval") {
		t.Fatalf("tampered-args approve reason = %q", reason)
	}
	recs, err := svc.PendingApprovals()
	if err != nil || len(recs) != 0 {
		t.Fatalf("records after tampered-args approve = %v err=%v, want deleted", recs, err)
	}
}

// An expired pending record cannot be approved late; it is deleted so a
// replay re-prompts with a fresh record.
func TestApprovePendingApprovalExpiredRefusesAndDeletes(t *testing.T) {
	h := newPendingApprovalHarness(t)
	h.seedPendingApproval(t, "call-1", string(safety.ApprovalStatusPending), time.Now().Add(-time.Hour))

	svc := h.service(t, nil)
	_, reason, err := svc.ApprovePendingApproval("call-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if reason != "pending approval expired" {
		t.Fatalf("expired approve reason = %q", reason)
	}
	recs, err := svc.PendingApprovals()
	if err != nil || len(recs) != 0 {
		t.Fatalf("records after expired approve = %v err=%v, want deleted", recs, err)
	}
}

// A policy change since the record was minted refuses approval (the
// decision is revalidated against the current policy, not recorded blind).
func TestApprovePendingApprovalPolicyMismatchRefuses(t *testing.T) {
	h := newPendingApprovalHarness(t)
	h.seedPendingApproval(t, "call-1", string(safety.ApprovalStatusPending), time.Now().UTC())

	svc := h.service(t, nil)
	svc.SetNeverAllow([]string{"Bash(rm -rf *)"}) // changes policy fingerprint
	_, reason, err := svc.ApprovePendingApproval("call-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "policy version changed") {
		t.Fatalf("policy-mismatch approve reason = %q", reason)
	}
	recs, err := svc.PendingApprovals()
	if err != nil || len(recs) != 0 {
		t.Fatalf("records after policy-mismatch approve = %v err=%v, want deleted", recs, err)
	}
}

// A tampered stored record must never be approved: integrity failure
// deletes it and surfaces the mismatch.
func TestApprovePendingApprovalTamperedRecordRefusesAndDeletes(t *testing.T) {
	h := newPendingApprovalHarness(t)
	h.seedPendingApproval(t, "call-1", string(safety.ApprovalStatusPending), time.Now().UTC())

	path := filepath.Join(h.dir, h.sid+session.PendingApprovalsSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(data), `"tool_name":"Bash"`, `"tool_name":"BashX"`, 1)
	if tampered == string(data) {
		t.Fatalf("test setup: replacement did not change file:\n%s", data)
	}
	if err := os.WriteFile(path, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := h.service(t, nil)
	_, reason, err := svc.ApprovePendingApproval("call-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "record hash mismatch") {
		t.Fatalf("tampered-record approve reason = %q", reason)
	}
	recs, err := svc.PendingApprovals()
	if err != nil || len(recs) != 0 {
		t.Fatalf("records after tampered approve = %v err=%v, want deleted", recs, err)
	}
}

// Approving an already-approved still-valid record is an idempotent
// success (no re-seal, no lifetime extension).
func TestApprovePendingApprovalAlreadyApprovedIsNoop(t *testing.T) {
	h := newPendingApprovalHarness(t)
	h.seedPendingApproval(t, "call-1", string(safety.ApprovalStatusApproved), time.Now().UTC())

	svc := h.service(t, nil)
	rec, reason, err := svc.ApprovePendingApproval("call-1", nil)
	if err != nil || reason != "" {
		t.Fatalf("approve already-approved = reason %q err %v", reason, err)
	}
	if rec.Status != safety.ApprovalStatusApproved {
		t.Fatalf("status = %s, want approved", rec.Status)
	}
	if honored, _, reason := svc.ResumePendingApproval("call-1", map[string]interface{}{"command": "git status"}); !honored {
		t.Fatalf("resume after noop approve not honored (%s)", reason)
	}
}

func TestRejectPendingApprovalSingleRecord(t *testing.T) {
	h := newPendingApprovalHarness(t)
	h.seedPendingApproval(t, "call-1", string(safety.ApprovalStatusPending), time.Now().UTC())
	h.seedPendingApproval(t, "call-2", string(safety.ApprovalStatusApproved), time.Now().UTC())

	svc := h.service(t, nil)
	removed, err := svc.RejectPendingApproval("call-1")
	if err != nil || !removed {
		t.Fatalf("reject call-1 = removed %v err %v", removed, err)
	}
	recs, err := svc.PendingApprovals()
	if err != nil || len(recs) != 1 || recs[0].ToolCallID != "call-2" {
		t.Fatalf("records after single reject = %v err=%v, want only call-2", recs, err)
	}
	if removed, err := svc.RejectPendingApproval("call-1"); err != nil || removed {
		t.Fatalf("re-reject call-1 = removed %v err %v, want false/nil", removed, err)
	}
	if removed, err := svc.RejectPendingApproval("missing"); err != nil || removed {
		t.Fatalf("reject missing = removed %v err %v, want false/nil", removed, err)
	}
	if _, err := svc.RejectPendingApproval(""); err == nil {
		t.Fatal("reject empty id must error, not delete by empty match")
	}
}
