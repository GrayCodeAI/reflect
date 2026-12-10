package safety

import (
	"testing"
	"time"
)

func testPendingApproval(t *testing.T) PendingApproval {
	t.Helper()
	pe := NewPermissionEngine()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	rec := pe.NewPendingApproval(ToolCallInfo{
		Name: "Bash",
		ID:   "call-1",
		Args: map[string]interface{}{"command": "git status"},
	}, now)
	return rec.WithStatus(ApprovalStatusApproved, now)
}

func TestCanonicalArgsHashIsOrderIndependent(t *testing.T) {
	a := CanonicalArgsHash(map[string]interface{}{"b": 2, "a": 1})
	b := CanonicalArgsHash(map[string]interface{}{"a": 1, "b": 2})
	if a != b {
		t.Fatalf("hashes differ by key order: %s vs %s", a, b)
	}
	c := CanonicalArgsHash(map[string]interface{}{"a": 1, "b": 3})
	if a == c {
		t.Fatal("different args produced same hash")
	}
}

func TestRevalidateHappyPath(t *testing.T) {
	pe := NewPermissionEngine()
	rec := testPendingApproval(t)
	verdict, reason := RevalidatePendingApproval(rec,
		map[string]interface{}{"command": "git status"}, pe.PolicyVersion(), rec.CreatedAt.Add(time.Minute))
	if verdict != ApprovalHonor {
		t.Fatalf("verdict = %s (%s), want honor", verdict, reason)
	}
}

func TestRevalidateTamperedArgsReprompts(t *testing.T) {
	pe := NewPermissionEngine()
	rec := testPendingApproval(t)
	verdict, _ := RevalidatePendingApproval(rec,
		map[string]interface{}{"command": "git push --force"}, pe.PolicyVersion(), rec.CreatedAt.Add(time.Minute))
	if verdict != ApprovalReprompt {
		t.Fatalf("tampered args verdict = %s, want reprompt", verdict)
	}
}

func TestRevalidatePolicyVersionMismatchReprompts(t *testing.T) {
	rec := testPendingApproval(t)
	verdict, _ := RevalidatePendingApproval(rec,
		map[string]interface{}{"command": "git status"}, "some-other-policy-version", rec.CreatedAt.Add(time.Minute))
	if verdict != ApprovalReprompt {
		t.Fatalf("policy mismatch verdict = %s, want reprompt", verdict)
	}
}

func TestRevalidateExpiredReprompts(t *testing.T) {
	pe := NewPermissionEngine()
	rec := testPendingApproval(t)
	verdict, _ := RevalidatePendingApproval(rec,
		map[string]interface{}{"command": "git status"}, pe.PolicyVersion(), rec.CreatedAt.Add(time.Hour))
	if verdict != ApprovalReprompt {
		t.Fatalf("expired verdict = %s, want reprompt", verdict)
	}
}

func TestRevalidatePendingStatusReprompts(t *testing.T) {
	pe := NewPermissionEngine()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	rec := pe.NewPendingApproval(ToolCallInfo{
		Name: "Bash", ID: "call-1",
		Args: map[string]interface{}{"command": "git status"},
	}, now)
	verdict, _ := RevalidatePendingApproval(rec,
		map[string]interface{}{"command": "git status"}, pe.PolicyVersion(), now)
	if verdict != ApprovalReprompt {
		t.Fatalf("unapproved record verdict = %s, want reprompt", verdict)
	}
}

func TestRevalidateTamperedRecordRejectsIntegrity(t *testing.T) {
	pe := NewPermissionEngine()
	rec := testPendingApproval(t)
	rec.ArgsHash = "deadbeef" // tamper after sealing
	verdict, _ := RevalidatePendingApproval(rec,
		map[string]interface{}{"command": "git status"}, pe.PolicyVersion(), rec.CreatedAt.Add(time.Minute))
	if verdict != ApprovalRejectIntegrity {
		t.Fatalf("tampered record verdict = %s, want reject_integrity", verdict)
	}
}

func TestPolicyVersionChangesWithAutonomyAndNeverAllow(t *testing.T) {
	pe := NewPermissionEngine()
	base := pe.PolicyVersion()
	pe.Autonomy = AutonomyYOLO
	if pe.PolicyVersion() == base {
		t.Fatal("policy version did not change with autonomy")
	}
	pe.Autonomy = AutonomySupervised
	pe.SetNeverAllow([]string{"Bash(rm *)"})
	if pe.PolicyVersion() == base {
		t.Fatal("policy version did not change with never-allow")
	}
	// Deterministic across engine instances with the same config (restart).
	other := NewPermissionEngine()
	if other.PolicyVersion() != base {
		t.Fatal("policy version not stable across fresh engines with same config")
	}
}

func TestPendingApprovalExpirySetFromCreation(t *testing.T) {
	rec := testPendingApproval(t)
	if rec.ExpiresAt == nil {
		t.Fatal("expected expiry to be set")
	}
	if !rec.ExpiresAt.Equal(rec.CreatedAt.Add(PendingApprovalTTL)) {
		t.Fatalf("expiry = %v, want created+%s", rec.ExpiresAt, PendingApprovalTTL)
	}
	if !rec.VerifyRecordHash() {
		t.Fatal("sealed record does not verify")
	}
}
