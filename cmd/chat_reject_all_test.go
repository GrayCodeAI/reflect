package cmd

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	contracts "github.com/GrayCodeAI/reflect/internal/contracts/policy"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

// Reject-all-pending (G03 remainder): pressing R at a permission prompt
// denies the active prompt and every queued permission prompt at once.
func TestPermissionRejectAllPendingDeniesQueue(t *testing.T) {
	m := newTestChatModel()
	mk := func(tool, summary string) safety.PermissionRequest {
		return safety.PermissionRequest{
			PermissionRequest: contracts.PermissionRequest{ToolName: tool, Summary: summary},
			Response:          make(chan bool, 1),
		}
	}
	first, second, third := mk("Bash", "git status"), mk("Write", "a.txt"), mk("Write", "b.txt")

	next, _ := m.Update(permissionAskMsg{req: first})
	cm := requireChatModel(t, next)
	next, _ = cm.Update(permissionAskMsg{req: second})
	cm = requireChatModel(t, next)
	next, _ = cm.Update(permissionAskMsg{req: third})
	cm = requireChatModel(t, next)
	if cm.permReq == nil || len(cm.permQueue) != 2 {
		t.Fatalf("setup: active=%v queued=%d, want active + 2 queued", cm.permReq != nil, len(cm.permQueue))
	}

	next, _ = cm.Update(tea.KeyPressMsg{Code: 'R', Text: "R"})
	cm = requireChatModel(t, next)
	if cm.permReq != nil || len(cm.permQueue) != 0 {
		t.Fatalf("reject-all left active=%v queued=%d", cm.permReq != nil, len(cm.permQueue))
	}
	for i, req := range []safety.PermissionRequest{first, second, third} {
		select {
		case allowed := <-req.Response:
			if allowed {
				t.Fatalf("request %d allowed by reject-all", i)
			}
		case <-time.After(time.Second):
			t.Fatalf("request %d never resolved", i)
		}
	}
	if got := lastSystemMessage(cm.messages); !strings.Contains(got, "Rejected all pending") {
		t.Fatalf("expected reject-all message, got %q", got)
	}
}

// Same for the high-risk approval prompt queue.
func TestApprovalRejectAllPendingDeniesQueue(t *testing.T) {
	m := newTestChatModel()
	mk := func(summary string) approvalAskMsg {
		return approvalAskMsg{
			req:      engine.ApprovalRequest{ToolName: "Bash", Category: engine.ApprovalNetwork, Summary: summary},
			response: make(chan engine.ApprovalResponse, 1),
		}
	}
	first, second := mk("curl a"), mk("curl b")

	next, _ := m.Update(approvalAskMsg{req: first.req, response: first.response})
	cm := requireChatModel(t, next)
	next, _ = cm.Update(approvalAskMsg{req: second.req, response: second.response})
	cm = requireChatModel(t, next)
	if cm.approvalReq == nil || len(cm.approvalQueue) != 1 {
		t.Fatalf("setup: active=%v queued=%d, want active + 1 queued", cm.approvalReq != nil, len(cm.approvalQueue))
	}

	next, _ = cm.Update(tea.KeyPressMsg{Code: 'R', Text: "R"})
	cm = requireChatModel(t, next)
	if cm.approvalReq != nil || len(cm.approvalQueue) != 0 {
		t.Fatalf("reject-all left active=%v queued=%d", cm.approvalReq != nil, len(cm.approvalQueue))
	}
	for i, resp := range []chan engine.ApprovalResponse{first.response, second.response} {
		select {
		case got := <-resp:
			if got != engine.ApprovalReject {
				t.Fatalf("request %d response = %v, want reject", i, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("request %d never resolved", i)
		}
	}
	if got := lastSystemMessage(cm.messages); !strings.Contains(got, "Rejected all pending") {
		t.Fatalf("expected reject-all message, got %q", got)
	}
}

func TestPromptCardsAdvertiseRejectAll(t *testing.T) {
	got := renderPermissionBox("Bash\nrun git status", 80, time.Now().Add(time.Minute))
	if !strings.Contains(got, "[R] Reject all pending") {
		t.Fatalf("permission card missing reject-all: %q", got)
	}
	got = renderApprovalBox("network: curl x", 80, time.Now().Add(time.Minute))
	if !strings.Contains(got, "[R] Reject all pending") {
		t.Fatalf("approval card missing reject-all: %q", got)
	}
}
