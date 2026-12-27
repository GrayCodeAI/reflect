package cmd

import (
	"encoding/base64"
	"io"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// Program Status (OSC 7501) is a read-only hint for the containing pane.
// Reports can leave the terminal in an inbox or event feed. Use fixed labels
// only, never the command, question text, tool arguments or credentials.
type programStatus struct {
	out  io.Writer
	last string
}

func newProgramStatus(out io.Writer, terminal string, tty bool) *programStatus {
	if !tty || !strings.EqualFold(terminal, "rove") {
		return nil
	}
	return &programStatus{out: out}
}

// Observe the resulting model, including commands that return *chatModel.
// A single observer on the UI loop covers queued prompts, timeouts and quit.
func (s *programStatus) observe(model tea.Model) {
	switch m := model.(type) {
	case chatModel:
		s.report(&m)
	case *chatModel:
		s.report(m)
	}
}

func (s *programStatus) report(m *chatModel) {
	var status, label string
	switch {
	case m == nil || m.quitting:
	case m.credentialReq != nil:
		status, label = "blocked:kind=auth", "Sign-in needed"
	case m.permReq != nil || m.approvalReq != nil || m.consentReq != nil:
		status, label = "blocked:kind=permission", "Approval needed"
	case m.askReq != nil:
		status, label = "blocked:kind=question", "Question waiting"
	case m.shell != nil || m.waiting || m.manualCompacting || m.parallelCancel != nil || (m.loopIsSpec && m.loopCancel != nil):
		status = "working"
	}
	if s.last == status {
		return
	}
	s.last = status
	if status == "" {
		_, _ = io.WriteString(s.out, "\x1b]7501;state=clear:id=reflect\a")
		return
	}
	fields := ":id=reflect:app=reflect"
	if label != "" {
		fields += ":msg=" + base64.StdEncoding.EncodeToString([]byte(label))
	}
	_, _ = io.WriteString(s.out, "\x1b]7501;state="+status+fields+"\a")
}
