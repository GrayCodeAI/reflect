package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/ext"
	parallelfeature "github.com/GrayCodeAI/reflect/internal/features/parallel"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestParallelStreamNeedsSuccessfulDone(t *testing.T) {
	for _, tt := range []struct {
		name string
		end  engine.StreamEvent
		want string
	}{
		{"complete", engine.StreamEvent{Type: "done", StopReason: engine.StopEndTurn}, ""},
		{"missing", engine.StreamEvent{}, "without a completion"},
		{"error", engine.StreamEvent{Type: "error", Content: "upstream failed"}, "upstream failed"},
		{"failed checks", engine.StreamEvent{Type: "done", StopReason: engine.StopChecksFailed}, "checks still fail"},
		{"cancelled", engine.StreamEvent{Type: "done", StopReason: engine.StopCancelled}, "cancelled"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			events := make(chan engine.StreamEvent, 2)
			events <- engine.StreamEvent{Type: "content", Content: "partial"}
			if tt.end.Type != "" {
				events <- tt.end
			}
			close(events)
			var progress string
			output, err := readParallelStream(t.Context(), events, func(text string) { progress += text })
			if output != "partial" || progress != output || (tt.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("output %q progress %q err %v", output, progress, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := readParallelStream(ctx, make(chan engine.StreamEvent), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("idle stream: %v", err)
	}
}

func TestParallelStreamDenialSurvivesSuccessText(t *testing.T) {
	for _, reason := range []engine.ToolTerminalReason{engine.ToolReasonPermission, engine.ToolReasonApproval} {
		events := make(chan engine.StreamEvent, 3)
		events <- engine.StreamEvent{Type: "tool_result", ToolName: "Write", ToolReason: reason, ToolState: engine.ToolStateFailed}
		events <- engine.StreamEvent{Type: "content", Content: "all done"}
		events <- engine.StreamEvent{Type: "done", StopReason: engine.StopEndTurn}
		close(events)
		_, err := readParallelStream(t.Context(), events, func(string) {})
		if err == nil || !strings.Contains(err.Error(), "Write was blocked") {
			t.Fatalf("denial %s was lost: %v", reason, err)
		}
	}
}

type parallelDenyExtension struct{ ext.Extension }

func (parallelDenyExtension) BeforeTool(context.Context, *ext.ToolCallRequest) (ext.ToolDecision, map[string]any, string, error) {
	return ext.DecisionDeny, nil, "blocked by parent extension", nil
}

func TestParallelWorkerInheritsBoundedPolicy(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	m := newTestChatModel()
	gate := &engine.ApprovalGate{
		Enabled: true, MaxAutoApprove: safety.AutonomySemi,
		Categories:   map[engine.ApprovalCategory]bool{engine.ApprovalNetwork: true},
		FlaggedTools: map[string]engine.ApprovalCategory{"Read": engine.ApprovalNetwork},
		ConfirmFn: func(engine.ApprovalRequest) engine.ApprovalResponse {
			t.Fatal("worker prompted the foreground user")
			return engine.ApprovalApprove
		},
	}
	m.session.SetApproval(gate)
	m.session.PermSvc().SetExtChain(ext.NewChain(parallelDenyExtension{}))
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	m.session.PermSvc().ApplyAutonomyOverrides(map[string]bool{"auto_network": false})
	m.session.PermSvc().SetNeverAllow([]string{"Bash"})
	if err := m.session.SetWorkMode(engine.WorkModeReview); err != nil {
		t.Fatal(err)
	}
	makeWorker := parallelWorkers(m.session, m.registry)
	gate.Enabled = false
	gate.Categories[engine.ApprovalNetwork] = false
	delete(gate.FlaggedTools, "Read")
	m.session.PermSvc().SetExtChain(nil)
	m.session.PermSvc().SetNeverAllow(nil)
	m.session.PermSvc().SetAutonomy(safety.AutonomySemi)
	dir := t.TempDir()
	child, err := makeWorker(dir)
	if err != nil {
		t.Fatal(err)
	}
	perms := child.PermSvc()
	if child.WorkMode() != engine.WorkModeReview || !child.Tools().ReadOnlyBash() || child.Tools().Registry() == m.registry {
		t.Fatal("child lost its read-only mode or shared the model tool list")
	}
	if !slices.Contains(perms.NeverAllow(), "Bash") || perms.AutonomyProfile().AutoNetwork || !perms.PolicySnapshot().Unattended {
		t.Fatal("child lost parent restrictions")
	}
	if ok, reason := perms.CheckApproval(t.Context(), "Read", nil); ok || !strings.Contains(reason, "approval") {
		t.Fatalf("unanswerable approval %t, %s", ok, reason)
	}
	if ok, reason := perms.CheckTool(t.Context(), safety.ToolCallInfo{Name: "Read"}); ok || reason != "blocked by parent extension" {
		t.Fatalf("extension %t, %s", ok, reason)
	}
}

func TestParallelWorkerWritesOnlyInOwnWorktree(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	parentDir, childDir := t.TempDir(), t.TempDir()
	t.Chdir(parentDir)
	reg := tool.NewRegistry(tool.FileWriteTool{})
	parent := engine.NewSession("test", "test", "system", reg)
	parent.SetWorkingDir(parentDir)
	parent.SetAllowedDirs([]string{parentDir})
	parent.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	child, err := parallelWorkers(parent, reg)(childDir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(child.PermSvc().AllowedDirs(), []string{childDir}) || child.WorkingDir() != childDir || parent.WorkingDir() != parentDir {
		t.Fatal("wrong worker or parent directory")
	}
	child.Tools().SetFileAuditDisabled(true)
	for _, path := range []string{"out.txt", filepath.Join(parentDir, "outside.txt")} {
		child.Tools().ExecuteOne(t.Context(), types.ToolCall{ID: path, Name: "Write", Arguments: map[string]any{"path": path, "content": "child only"}}, nil, nil, 0, "test")
	}
	if b, err := os.ReadFile(filepath.Join(childDir, "out.txt")); err != nil || string(b) != "child only" {
		t.Fatalf("child write: %q %v", b, err)
	}
	if files, err := os.ReadDir(parentDir); err != nil || len(files) != 0 {
		t.Fatalf("unexpected parent writes %v %v", files, err)
	}
}

func TestParallelUpdateLeavesForegroundIntact(t *testing.T) {
	m := newTestChatModel()
	m.waiting = true
	m.partial.WriteString("foreground")
	m.parallelID = 3
	m.parallelCancel = func() {}
	m.messages = []displayMsg{{role: "system", summary: parallelEntry(3), content: "launch"}, {role: "user", content: "new prompt"}}
	for _, update := range []parallelUpdateMsg{{id: 2, done: true, content: "old"}, {id: 3, content: "grid"}} {
		next, _ := m.handleParallelUpdate(update)
		*m = next.(chatModel)
		if m.parallelCancel == nil {
			t.Fatal("stale completion or progress cleared running workers")
		}
	}
	if m.messages[0].content != "grid" {
		t.Fatal("no live progress")
	}
	m.parallelCancel = nil // user stopped this run
	next, _ := m.handleParallelUpdate(parallelUpdateMsg{id: 3, done: true, content: "recover here"})
	updated := next.(chatModel)
	if !updated.waiting || updated.partial.String() != "foreground" || len(updated.messages) != 2 || updated.messages[0].content != "recover here" || updated.messages[1].content != "new prompt" {
		t.Fatalf("foreground affected: %+v", updated.messages)
	}
}

func parallelTestRepo(t *testing.T) string {
	t.Helper()
	storage.SetTestDirs(t, t.TempDir())
	root := t.TempDir()
	tmp := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, tmp)
	}
	runGitTestCmd(t, root, "init", "-b", "feature")
	runGitTestCmd(t, root, "-c", "user.email=tests@example.com", "-c", "user.name=Tests", "commit", "--allow-empty", "-m", "base")
	return root
}

func TestParallelCommandUsesSessionHead(t *testing.T) {
	root := parallelTestRepo(t)
	m := newTestChatModel()
	m.session.SetWorkingDir(root)
	_, cmd := m.handleParallelCommand([]string{"/parallel", "2", "first", "|", "second"}, "")
	if cmd == nil || m.parallelCancel == nil || m.parallelID == 0 {
		t.Fatal("missing background command")
	}
	m.session = nil // changing the UI selection must not redirect the workers
	done := cmd().(parallelUpdateMsg)
	if !done.done || done.id != m.parallelID || !strings.Contains(done.content, "2 done, 0 failed") {
		t.Fatal(done.content)
	}
	assertParallelRecovery(t, root, done.content, 2)
	next, _ := m.handleParallelUpdate(done)
	if next.(chatModel).parallelCancel != nil {
		t.Fatal("completed run still marked active")
	}
}

func TestParallelCancelShowsRecovery(t *testing.T) {
	root := parallelTestRepo(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := parallelfeature.Request{Workers: 1, Tasks: []string{"first", "second"}}
	summary := runParallelTasks(ctx, root, req, NewAgentGrid(req.Tasks, 80, 30), func(string) (*engine.Session, error) {
		return nil, errors.New("agent should not start after cancellation")
	}, func(string) { cancel() })
	if !strings.Contains(summary, "Parallel tasks stopped") || !strings.Contains(summary, "0 done") || strings.Contains(summary, "agent should not start") {
		t.Fatal(summary)
	}
	assertParallelRecovery(t, root, summary, 1)
}

func assertParallelRecovery(t *testing.T, root, summary string, count int) {
	t.Helper()
	seen := 0
	for _, entry := range strings.Split(runGitTestCmd(t, root, "worktree", "list", "--porcelain"), "\n\n") {
		if !strings.Contains(entry, "branch refs/heads/reflect-parallel/") {
			continue
		}
		seen++
		for _, line := range strings.Split(entry, "\n") {
			for _, prefix := range []string{"worktree ", "branch refs/heads/"} {
				if value, ok := strings.CutPrefix(line, prefix); ok && !strings.Contains(summary, value) {
					t.Fatalf("missing retained %q in %s", value, summary)
				}
			}
		}
	}
	if seen != count {
		t.Fatalf("kept %d worktrees, want %d. %s", seen, count, summary)
	}
}
