package cmd

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/GrayCodeAI/reflect/internal/engine"
)

func TestProgramStatusApprovalLifecycle(t *testing.T) {
	var out strings.Builder
	if newProgramStatus(&out, "rove", false) != nil || newProgramStatus(&out, "other", true) != nil {
		t.Fatal("program status enabled outside a Rove terminal")
	}
	m := newTestChatModel()
	m.programStatus = newProgramStatus(&out, "rove", true)
	m.waiting = true
	m.programStatus.report(m)
	response := make(chan engine.ApprovalResponse, 1)
	next, _ := m.Update(approvalAskMsg{req: engine.ApprovalRequest{ToolName: "Bash", Category: engine.ApprovalNetwork, Summary: "private command"}, response: response})
	blocked := requireChatModel(t, next)
	blocked.programStatus.report(blocked)
	next, _ = blocked.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	cm := requireChatModel(t, next)
	cm.waiting = false
	cm.programStatus.report(cm)
	cm.programStatus.report(nil)
	working := "\x1b]7501;state=working:id=reflect:app=reflect\a"
	permission := "\x1b]7501;state=blocked:kind=permission:id=reflect:app=reflect:msg=QXBwcm92YWwgbmVlZGVk\a"
	clearStatus := "\x1b]7501;state=clear:id=reflect\a"
	if got, want := out.String(), working+permission+working+clearStatus; got != want {
		t.Fatalf("status reports = %q, want %q", got, want)
	}
}

func TestProgramStatusPromptKindsAndExit(t *testing.T) {
	var out strings.Builder
	status := newProgramStatus(&out, "rove", true)
	m := &chatModel{askReq: &askUserMsg{}}
	status.report(m)
	m.askReq = nil
	m.credentialReq = &credentialAskMsg{}
	status.report(m)
	status.report(nil)
	got := out.String()
	if !strings.Contains(got, "blocked:kind=question") || !strings.Contains(got, "blocked:kind=auth") || !strings.HasSuffix(got, "state=clear:id=reflect\a") {
		t.Fatalf("unexpected status reports: %q", got)
	}
}
