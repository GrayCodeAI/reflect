package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

func TestRunSubcommand_UsesBashToolForSafeCommand(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	result, run := (&runSubcommand{}).Handle(m, []string{"printf", "hello"}, "/run printf hello")
	cm := completeShell(t, result, run)

	if len(cm.messages) == 0 {
		t.Fatal("expected display message")
	}
	last := cm.messages[len(cm.messages)-1]
	if last.role != "system" {
		t.Fatalf("last role = %q, want system", last.role)
	}
	if !strings.Contains(cm.messages[0].content, "$ printf hello") || !strings.Contains(last.content, "hello") {
		t.Fatalf("display output = %q, want command and hello", last.content)
	}
	msgs := cm.session.RawMessages()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "hello") {
		t.Fatalf("session messages = %#v, want command output context", msgs)
	}
}

func TestRunSubcommand_ReportsFailedPipelineWithDiagnostics(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	result, run := (&runSubcommand{}).Handle(m, []string{"printf 'build diagnostic\\n'; false | tail -5"}, "/run printf 'build diagnostic\\n'; false | tail -5")
	cm := completeShell(t, result, run)
	last := cm.messages[len(cm.messages)-1]
	if last.role != "error" || !strings.Contains(last.content, "build diagnostic") || !strings.Contains(last.content, "exit code:") {
		t.Fatalf("failed check appeared successful or lost its diagnostic: role=%s output=%q", last.role, last.content)
	}
}

func TestRunSubcommand_RespectsSpecStageGate(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetSpecStage(safety.SpecStageSpecify)

	result, run := (&runSubcommand{}).Handle(m, []string{"printf", "hello"}, "/run printf hello")
	cm := completeShell(t, result, run)

	if len(cm.messages) == 0 {
		t.Fatal("expected display message")
	}
	last := cm.messages[len(cm.messages)-1]
	if last.role != "error" {
		t.Fatalf("last role = %q, want error", last.role)
	}
	if !strings.Contains(last.content, "Spec stage active") {
		t.Fatalf("display output = %q, want spec-gate denial", last.content)
	}
	if got := len(cm.session.RawMessages()); got != 0 {
		t.Fatalf("session messages = %d, want 0 after denied command", got)
	}
}

func TestRunSubcommand_BashToolBlocksEnvDumpEvenWhenBypassed(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	result, run := (&runSubcommand{}).Handle(m, []string{"env"}, "/run env")
	cm := completeShell(t, result, run)

	if len(cm.messages) == 0 {
		t.Fatal("expected display message")
	}
	last := cm.messages[len(cm.messages)-1]
	if last.role != "error" {
		t.Fatalf("last role = %q, want error", last.role)
	}
	if !strings.Contains(last.content, "blocked: dumping environment variables") {
		t.Fatalf("display output = %q, want BashTool env dump block", last.content)
	}
}

func TestRunSubcommand_AllowsNamedGoDiagnostics(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	result, run := (&runSubcommand{}).Handle(m, []string{"go", "env", "GOTOOLCHAIN"}, "/run go env GOTOOLCHAIN")
	cm := completeShell(t, result, run)
	if len(cm.messages) == 0 {
		t.Fatal("expected display message")
	}
	last := cm.messages[len(cm.messages)-1]
	if last.role == "error" || strings.Contains(last.content, "blocked:") || !strings.Contains(cm.messages[0].content, "$ go env GOTOOLCHAIN") {
		t.Fatalf("safe Go diagnostic failed in CLI: role=%s output=%q", last.role, last.content)
	}
}

func TestTestSubcommand_DetectsNonzeroExit(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	result, run := (&testSubcommand{}).Handle(m, []string{"false"}, "/test false")
	cm := completeShell(t, result, run)

	if len(cm.messages) == 0 {
		t.Fatal("expected display message")
	}
	last := cm.messages[len(cm.messages)-1]
	if last.role != "system" {
		t.Fatalf("last role = %q, want system", last.role)
	}
	if !strings.Contains(last.content, "Tests failed:") || !strings.Contains(last.content, "exit code") {
		t.Fatalf("display output = %q, want failed test output", last.content)
	}
	msgs := cm.session.RawMessages()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "Please fix these test failures") {
		t.Fatalf("session messages = %#v, want failure context", msgs)
	}
}

func TestLintSubcommandQueuesActualFailureOnly(t *testing.T) {
	for _, tc := range []struct {
		command string
		failed  bool
	}{
		{command: "printf 'compiler diagnostic'; false | tail -5", failed: true},
		{command: "printf '0 issues.'"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			m := newTestChatModel()
			m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)
			result, run := (&lintSubcommand{}).Handle(m, []string{tc.command}, "/lint "+tc.command)
			cm := completeShell(t, result, run)
			messages := cm.session.RawMessages()
			if tc.failed {
				if len(messages) != 1 || !strings.Contains(messages[0].Content, "Please fix these lint issues") || !strings.Contains(messages[0].Content, "compiler diagnostic") {
					t.Fatalf("lost repair diagnostics: %#v", messages)
				}
			} else if len(messages) != 0 || !strings.Contains(cm.messages[len(cm.messages)-1].content, "No lint issues") {
				t.Fatalf("successful linter triggered unnecessary repairs: %#v", messages)
			}
		})
	}
}

func TestTestSubcommandDoesNotTreatDenialAsTestFailure(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	result, run := (&testSubcommand{}).Handle(m, []string{"env"}, "/test env")
	cm := completeShell(t, result, run)
	if len(cm.session.RawMessages()) != 0 || cm.messages[len(cm.messages)-1].role != "error" {
		t.Fatal("blocked command was queued as a code repair")
	}
}

func completeShell(t *testing.T, model tea.Model, run tea.Cmd) *chatModel {
	t.Helper()
	cm := requireChatModel(t, model)
	if run == nil || cm.shell == nil || !strings.Contains(cm.assembleViewportContent(100), "Esc or Ctrl+C") {
		t.Fatal("shell command did not start with a visible cancel shortcut")
	}
	done, _ := cm.Update(run())
	cm = requireChatModel(t, done)
	if cm.shell != nil || strings.Contains(cm.assembleViewportContent(100), "Esc or Ctrl+C") {
		t.Fatal("shell command still appears busy after completion")
	}
	return cm
}

func TestShellCommandStatusUsesExitCode(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	result, run := m.handleCommand("/test printf 'expected exit code: 0'")
	cm := completeShell(t, result, run)
	if cm.messages[len(cm.messages)-1].content != "All tests passed." || len(cm.session.RawMessages()) != 0 {
		t.Fatal("successful command generated a repair request based on its output")
	}
}

func TestShellCommandCanAnswerPermission(t *testing.T) {
	for _, key := range []string{"y", "n", "esc"} {
		t.Run(key, func(t *testing.T) {
			m := newTestChatModel()
			m.session.PermSvc().SetAutonomy(safety.AutonomyManual)
			ask := make(chan safety.PermissionRequest, 1)
			m.session.PermSvc().SetPermissionFn(func(req safety.PermissionRequest) { ask <- req })
			result, run := m.handleCommand("/run printf granted")
			cm := requireChatModel(t, result)
			if run == nil {
				t.Fatal("command blocked the UI")
			}
			defer cm.shell.cancel()
			done := make(chan tea.Msg, 1)
			go func() { done <- run() }()
			select {
			case req := <-ask:
				model, _ := cm.Update(permissionAskMsg{req: req})
				cm = requireChatModel(t, model)
			case msg := <-done:
				t.Fatalf("expected permission request before completion, got %+v", msg)
			case <-time.After(5 * time.Second):
				t.Fatal("command never asked for permission")
			}
			k := tea.KeyPressMsg{Code: rune(key[0]), Text: key}
			if key == "esc" {
				k = tea.KeyPressMsg{Code: tea.KeyEsc}
			}
			result, _ = cm.Update(k)
			cm = requireChatModel(t, result)
			select {
			case msg := <-done:
				result, _ = cm.Update(msg)
			case <-time.After(5 * time.Second):
				t.Fatal("permission response did not unblock shell command")
			}
			cm = requireChatModel(t, result)
			if cm.permReq != nil || cm.shell != nil {
				t.Fatal("prompt or job survived completion")
			}
			if got := len(cm.session.RawMessages()); (got == 1) != (key == "y") {
				t.Fatalf("after %s: %d messages, last display = %+v", key, got, cm.messages[len(cm.messages)-1])
			}
		})
	}
}

func TestShellCommandCancelPreservesDraft(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, prefix := range []string{"/run ", "/test ", "/lint ", "!"} {
		t.Run(prefix, func(t *testing.T) {
			m := newTestChatModel()
			m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)
			started := filepath.Join(t.TempDir(), "started")
			m.input.SetValue(prefix + "printf ready > '" + started + "'; sleep 12")
			cm, run := m.submitUserMessage()
			if run == nil || cm.shell == nil {
				t.Fatal("expected an asynchronous command")
			}
			defer cm.shell.cancel()
			done := make(chan tea.Msg, 1)
			go func() { done <- run() }()
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Stat(started); err == nil {
					break
				}
				select {
				case msg := <-done:
					t.Fatalf("command ended before cancellation: %+v", msg)
				case <-time.After(10 * time.Millisecond):
					if time.Now().After(deadline) {
						t.Fatal("command never started")
					}
				}
			}
			cm.input.SetValue("next prompt")
			draft, _ := cm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			key := tea.KeyPressMsg{Code: tea.KeyEsc}
			if prefix == "/run " || prefix == "!" {
				key = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
			}
			stopped, _ := draft.Update(key)
			select {
			case msg := <-done:
				final, _ := stopped.Update(msg)
				got := requireChatModel(t, final)
				if got.input.Value() != "next prompt" || got.shell != nil || got.waiting || got.quitting || len(got.session.RawMessages()) != 0 || got.messages[len(got.messages)-1].content != "Command cancelled." {
					t.Fatalf("bad state after cancellation: input=%q, last message=%+v", got.input.Value(), got.messages[len(got.messages)-1])
				}
			case <-time.After(4 * time.Second):
				t.Fatal("cancellation did not stop the command")
			}
		})
	}
}

func TestShellCommandExplicitFailureDoesNotStartAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command fixture")
	}
	m := newTestChatModel()
	m.input.SetValue("!printf 'unknown command' >&2; false # the question is here")
	next, run := m.submitUserMessage()
	cm := completeShell(t, next, run)
	if cm.waiting || len(cm.session.RawMessages()) > 0 {
		t.Fatal("explicit shell input silently started an agent turn")
	}
	last := cm.messages[len(cm.messages)-1]
	if last.role != "error" || !strings.Contains(last.content, "exit code: 1") {
		t.Fatalf("missing exit code alongside diagnostic: %+v", last)
	}
}

func TestShellCommandStaleResultCannotChangeAnotherSession(t *testing.T) {
	m := newTestChatModel()
	m.session.PermSvc().SetAutonomy(safety.AutonomyYOLO)
	_, run := m.handleCommand("/run printf private")
	msg := run()
	m.session = newTestChatModel().session
	n := len(m.messages)
	final, _ := m.Update(msg)
	cm := requireChatModel(t, final)
	if cm.shell != nil || len(cm.messages) != n || len(cm.session.RawMessages()) != 0 {
		t.Fatal("result reached another session")
	}
}
