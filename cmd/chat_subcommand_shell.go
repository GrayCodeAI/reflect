package cmd

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/features/shellmode"
)

// A local command is independent of the agent stream. In particular, typing
// during a check must never steer an agent or enqueue a prompt for later.
type shellJob struct {
	ctx           context.Context
	cancel        context.CancelFunc
	session       *engine.Session
	kind, command string
}

type shellDoneMsg struct {
	job      *shellJob
	status   engine.ShellCommandResult
	direct   shellmode.Result
	messages []displayMsg
	err      error
}

func (m *chatModel) startShell(kind, command string) (tea.Model, tea.Cmd) {
	if m.shell != nil || m.waiting {
		return m, nil
	}
	if m.session == nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: "Error: no active session"})
		return m, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &shellJob{ctx: ctx, cancel: cancel, kind: kind, command: command, session: m.session}
	m.shell = job
	m.messages = append(m.messages, displayMsg{role: "system", content: "$ " + command})
	m.viewDirty = true
	m.updateViewportContent()
	// The engine can block on permission callbacks that only Update can answer.
	// Capture the job alone. All display and conversation writes stay in Update.
	return m, func() tea.Msg {
		msg := shellDoneMsg{job: job}
		if ctx.Err() == nil {
			switch kind {
			case "!", "auto":
				msg.direct = shellmode.ExecuteShell(ctx, command)
			default:
				msg.status = job.session.RunUserShellCommandResult(ctx, command, 0)
			}
		}
		return msg
	}
}

func (m chatModel) finishShell(msg shellDoneMsg) (tea.Model, tea.Cmd) {
	job := msg.job
	if job == nil || job != m.shell {
		return m, nil
	}
	m.shell = nil
	defer job.cancel()
	if job.session != m.session || m.quitting {
		return m, nil
	}
	if job.kind == "local" && msg.err != nil {
		m.messages = append(m.messages, displayMsg{role: "error", content: msg.err.Error()})
	} else if job.ctx.Err() != nil {
		m.messages = append(m.messages, displayMsg{role: "system", content: "Command cancelled."})
	} else if job.kind == "local" {
		m.messages = append(m.messages, msg.messages...)
	} else if job.kind == "!" || job.kind == "auto" {
		m.showShellResult(msg.direct, job.kind == "auto")
	} else {
		m.showCheckResult(job, msg.status)
	}
	m.viewDirty = true
	m.updateViewportContent()
	return m, nil
}

func (m *chatModel) showCheckResult(job *shellJob, result engine.ShellCommandResult) {
	output := strings.TrimSpace(result.Output)
	role := "system"
	var contextText string
	switch {
	case result.IsError && (job.kind == "run" || !result.CommandFailed):
		role = "error"
	case job.kind == "run":
		contextText = fmt.Sprintf("[Command output: %s]\n```\n%s\n```", job.command, output)
		if output == "" {
			output = "Command completed."
		}
	case job.kind == "test":
		if result.IsError {
			contextText = fmt.Sprintf("[Test failures]\n```\n%s\n```\nPlease fix these test failures.", output)
			output = "Tests failed:\n" + output
		} else {
			output = "All tests passed."
		}
	case job.kind == "lint":
		if result.IsError {
			contextText = fmt.Sprintf("[Lint output]\n```\n%s\n```\nPlease fix these lint issues.", output)
			output = "Lint issues:\n" + output
		} else {
			output = "No lint issues."
		}
	}
	m.messages = append(m.messages, displayMsg{role: role, content: output})
	if contextText != "" {
		m.session.AddUser(contextText)
	}
}

// startLocalOperation shares the cancellable command slot with non-shell
// work. Never let a callback mutate the chat model off the UI thread.
func (m *chatModel) startLocalOperation(label string, run func(context.Context) ([]displayMsg, error)) (tea.Model, tea.Cmd) {
	if m.shell != nil || m.waiting || m.streamCancelled {
		return m, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &shellJob{ctx: ctx, cancel: cancel, session: m.session, kind: "local"}
	m.shell = job
	m.messages = append(m.messages, displayMsg{role: "system", content: label})
	m.viewDirty = true
	m.updateViewportContent()
	return m, func() tea.Msg {
		done := shellDoneMsg{job: job}
		if ctx.Err() == nil {
			done.messages, done.err = run(ctx)
		}
		return done
	}
}
