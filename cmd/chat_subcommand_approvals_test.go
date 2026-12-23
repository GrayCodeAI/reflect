package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	commandfeature "github.com/GrayCodeAI/reflect/internal/features/commands"
	reflectsession "github.com/GrayCodeAI/reflect/internal/session"
)

// approvalsTestModel builds a chat model whose session permission service
// is backed by a temp-dir pending-approval store, simulating records that
// survived an interruption.
func approvalsTestModel(t *testing.T) (*chatModel, *engine.FilePendingApprovalStore, string) {
	t.Helper()
	root := t.TempDir()
	store := engine.NewFilePendingApprovalStore(filepath.Join(root, "sessions"))
	store.ChainDir = filepath.Join(root, "securitylog")
	sid := "approval-cmd-session"
	m := newTestChatModel()
	m.session.PermSvc().SetPendingApprovalStore(store, func() string { return sid })
	return m, store, sid
}

func seedApprovalRecord(t *testing.T, store *engine.FilePendingApprovalStore, sid, id, command string, status safety.PendingApprovalStatus, created time.Time) safety.PendingApproval {
	t.Helper()
	pe := safety.NewPermissionEngine()
	rec := pe.NewPendingApproval(safety.ToolCallInfo{
		Name: "Bash",
		ID:   id,
		Args: map[string]interface{}{"command": command},
	}, created)
	if status == safety.ApprovalStatusApproved {
		rec = rec.WithStatus(safety.ApprovalStatusApproved, created)
	}
	if err := store.Save(sid, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestApprovalsCommandRegisteredAndCatalogued(t *testing.T) {
	registered, ok := subcommandRegistry.Lookup("approvals")
	if !ok {
		t.Fatal("/approvals not registered in subcommandRegistry")
	}
	if registered.Name() != "approvals" || registered.Description() == "" {
		t.Fatalf("Name = %q, Description = %q", registered.Name(), registered.Description())
	}
	if commandfeature.BuiltInDescriptions()["/approvals"] == "" {
		t.Fatal("/approvals missing from BuiltInDescriptions")
	}
	if commandfeature.Category("/approvals") != "Settings" {
		t.Fatalf("Category(/approvals) = %q, want Settings", commandfeature.Category("/approvals"))
	}
	if err := commandfeature.ValidateBuiltIns(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalsListRendersSeededEntriesAndIsReadOnly(t *testing.T) {
	m, store, sid := approvalsTestModel(t)
	created := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	seedApprovalRecord(t, store, sid, "call-1", "git status", safety.ApprovalStatusPending, created)
	seedApprovalRecord(t, store, sid, "call-2", "git diff", safety.ApprovalStatusApproved, created)

	path := filepath.Join(store.Dir, sid+reflectsession.PendingApprovalsSuffix)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	m.handleCommand("/approvals")
	got := lastSystemMessage(m.messages)
	wantHash := safety.CanonicalArgsHash(map[string]interface{}{"command": "git status"})
	for _, fragment := range []string{
		"Persisted pending approvals (2):",
		"call-1 tool=Bash status=pending",
		"args_sha256=" + wantHash[:12],
		"created=" + created.Format(time.RFC3339),
		"expires=",
		"call-2 tool=Bash status=approved",
	} {
		if !strings.Contains(got, fragment) {
			t.Fatalf("/approvals output %q missing %q", got, fragment)
		}
	}

	// Listing again must not mutate the store file.
	m.handleCommand("/approvals")
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("/approvals list mutated the pending-approval store file")
	}
	recs, err := m.session.PermSvc().PendingApprovals()
	if err != nil || len(recs) != 2 {
		t.Fatalf("records after list = %v err=%v, want 2 unchanged", recs, err)
	}
}

func TestApprovalsEmptyState(t *testing.T) {
	m, _, _ := approvalsTestModel(t)
	m.handleCommand("/approvals")
	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "No persisted pending approvals for this session.") {
		t.Fatalf("empty /approvals = %q", got)
	}
}

func TestApprovalsApproveFlowRevalidatesOnResume(t *testing.T) {
	m, store, sid := approvalsTestModel(t)
	seedApprovalRecord(t, store, sid, "call-1", "git status", safety.ApprovalStatusPending, time.Now().UTC())

	m.handleCommand("/approvals approve call-1")
	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "Approved pending approval call-1 (Bash)") {
		t.Fatalf("approve output %q", got)
	}
	recs, err := m.session.PermSvc().PendingApprovals()
	if err != nil || len(recs) != 1 || recs[0].Status != safety.ApprovalStatusApproved {
		t.Fatalf("records after approve = %v err=%v, want one approved", recs, err)
	}
	// Honoring still goes through ResumePendingApproval: exact args
	// honored, tampered args re-prompt.
	if honored, _, reason := m.session.PermSvc().ResumePendingApproval("call-1", map[string]interface{}{"command": "git status"}); !honored {
		t.Fatalf("exact-args resume after approve not honored (%s)", reason)
	}
	if honored, _, _ := m.session.PermSvc().ResumePendingApproval("call-1", map[string]interface{}{"command": "git diff"}); honored {
		t.Fatal("tampered-args resume honored after approve")
	}
}

func TestApprovalsApproveExpiredRefused(t *testing.T) {
	m, store, sid := approvalsTestModel(t)
	seedApprovalRecord(t, store, sid, "call-1", "git status", safety.ApprovalStatusPending, time.Now().Add(-time.Hour))

	m.handleCommand("/approvals approve call-1")
	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "Approval not recorded for call-1") || !strings.Contains(got, "expired") {
		t.Fatalf("expired approve output %q", got)
	}
	recs, err := m.session.PermSvc().PendingApprovals()
	if err != nil || len(recs) != 0 {
		t.Fatalf("records after expired approve = %v err=%v, want deleted", recs, err)
	}
}

func TestApprovalsRejectSingleAndUnknown(t *testing.T) {
	m, store, sid := approvalsTestModel(t)
	seedApprovalRecord(t, store, sid, "call-1", "git status", safety.ApprovalStatusPending, time.Now().UTC())
	seedApprovalRecord(t, store, sid, "call-2", "git diff", safety.ApprovalStatusApproved, time.Now().UTC())

	m.handleCommand("/approvals reject call-1")
	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "Rejected pending approval call-1") {
		t.Fatalf("reject output %q", got)
	}
	recs, err := m.session.PermSvc().PendingApprovals()
	if err != nil || len(recs) != 1 || recs[0].ToolCallID != "call-2" {
		t.Fatalf("records after reject = %v err=%v, want only call-2", recs, err)
	}

	m.handleCommand("/approvals reject missing")
	got = lastSystemMessage(m.messages)
	if !strings.Contains(got, `No persisted pending approval for tool call "missing"`) {
		t.Fatalf("reject unknown output %q", got)
	}
}

func TestApprovalsRejectAllDrainsStore(t *testing.T) {
	m, store, sid := approvalsTestModel(t)
	seedApprovalRecord(t, store, sid, "call-1", "git status", safety.ApprovalStatusPending, time.Now().UTC())
	seedApprovalRecord(t, store, sid, "call-2", "git diff", safety.ApprovalStatusApproved, time.Now().UTC())

	m.handleCommand("/approvals reject-all")
	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "Rejected all persisted pending approvals (2 removed)") {
		t.Fatalf("reject-all output %q", got)
	}
	recs, err := m.session.PermSvc().PendingApprovals()
	if err != nil || len(recs) != 0 {
		t.Fatalf("records after reject-all = %v err=%v, want empty", recs, err)
	}
	m.handleCommand("/approvals")
	if got := lastSystemMessage(m.messages); !strings.Contains(got, "No persisted pending approvals") {
		t.Fatalf("post-reject-all list %q, want empty state", got)
	}
}

func TestApprovalsUsageErrors(t *testing.T) {
	m, _, _ := approvalsTestModel(t)
	for _, tc := range []string{"/approvals approve", "/approvals reject"} {
		m.handleCommand(tc)
		got := lastSystemMessage(m.messages)
		if !strings.Contains(got, "Usage: /approvals "+strings.TrimPrefix(tc, "/approvals ")) {
			t.Fatalf("%s output %q, want usage error", tc, got)
		}
	}
	m.handleCommand("/approvals bogus-action")
	if got := lastSystemMessage(m.messages); !strings.Contains(got, approvalsUsage) {
		t.Fatalf("unknown action output %q, want usage", got)
	}
}

func TestPermissionApprovalsDelegatesToApprovalsCommand(t *testing.T) {
	m, store, sid := approvalsTestModel(t)
	seedApprovalRecord(t, store, sid, "call-1", "git status", safety.ApprovalStatusPending, time.Now().UTC())
	m.handleCommand("/permission approvals")
	got := lastSystemMessage(m.messages)
	if !strings.Contains(got, "Persisted pending approvals (1):") || !strings.Contains(got, "call-1") {
		t.Fatalf("/permission approvals output %q", got)
	}
}
