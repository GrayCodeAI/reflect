package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/permissions/stableid"
)

var errNoInteractivePromptInput = errors.New("no interactive terminal available for permission prompt")

type promptInput struct {
	reader *bufio.Reader
	close  func()
	// unblock, when non-nil, interrupts a blocked ReadString on the
	// reader (used by readLineCtx on ctx expiry). Only the /dev/tty
	// branch sets it (closing the tty fails the read); the stdin branch
	// leaves it nil because stdin must never be closed.
	unblock func()
}

func openPromptInput() promptInput {
	if isStdinTerminal() {
		return promptInput{
			reader: bufio.NewReader(os.Stdin),
			close:  func() {},
		}
	}

	tty, err := os.Open("/dev/tty")
	if err != nil {
		return promptInput{close: func() {}}
	}
	return promptInput{
		reader: bufio.NewReader(tty),
		close: func() {
			_ = tty.Close()
		},
		// Closing the tty fails a blocked ReadString, letting
		// readLineCtx retire its goroutine instead of abandoning it.
		// (close may run again via the promptInput.close deferred by
		// callers; a second Close just returns an ignored error.)
		unblock: func() {
			_ = tty.Close()
		},
	}
}

func (p promptInput) readLine(prompt string) (string, error) {
	if p.reader == nil {
		return "", errNoInteractivePromptInput
	}
	_, _ = fmt.Fprint(os.Stderr, prompt)
	answer, err := p.reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(answer), nil
}

// readLineCtx is readLine with a deadline: it abandons the wait when ctx
// expires and returns ctx.Err(). The blocking ReadString runs in a
// goroutine feeding a buffered (cap 1) channel, so the goroutine can
// always deliver its result and exit once unblocked. On expiry, a
// non-nil unblock (the /dev/tty branch) closes the tty to fail the
// blocked read and free the goroutine. On the stdin branch unblock is
// nil — stdin is never closed — so the goroutine stays blocked in
// ReadString(os.Stdin) for the process lifetime: a documented
// abandonment (one leaked goroutine, and input typed later could be
// consumed by it rather than a subsequent prompt's fresh reader).
// Callers that time out fail closed, so the leak never gates progress.
func (p promptInput) readLineCtx(ctx context.Context, prompt string) (string, error) {
	if p.reader == nil {
		return "", errNoInteractivePromptInput
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	_, _ = fmt.Fprint(os.Stderr, prompt)
	type lineResult struct {
		line string
		err  error
	}
	ch := make(chan lineResult, 1)
	go func() {
		line, err := p.reader.ReadString('\n')
		ch <- lineResult{line: line, err: err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return "", r.err
		}
		return strings.TrimSpace(r.line), nil
	case <-ctx.Done():
		if p.unblock != nil {
			p.unblock()
		}
		return "", ctx.Err()
	}
}

func configureInteractivePrompts(sess *engine.Session, input promptInput) {
	sess.PermSvc().SetPermissionFn(func(req safety.PermissionRequest) {
		answer, err := input.readLine(formatInteractivePermissionPrompt(req))
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "\nAllow %s: %s (denied: %v)\n", req.ToolName, req.Summary, err)
			resolvePermissionResponse(&req, false)
			return
		}
		answer = strings.ToLower(strings.TrimSpace(answer))
		allow := answer == "y" || answer == "yes"
		var remember func()
		switch answer {
		case "s", "session":
			allow = true
			remember = func() { _ = rememberSessionPermission(sess, &req, true) }
		case "d", "deny-session":
			allow = false
			remember = func() { _ = sess.PermSvc().RememberSessionTool(req.ToolName, false) }
		case "p", "allow-project", "x", "deny-project":
			decision := stableid.Allow
			if answer == "x" || answer == "deny-project" {
				decision = stableid.Deny
			}
			allow = sess.PermSvc().ExactRulesConfigured()
			if decision == stableid.Deny {
				allow = false
			}
			if allow {
				remember = func() { _, _ = rememberExactPermissionForSession(sess, &req, decision) }
			}
		}
		if !resolvePermissionResponse(&req, allow) {
			// A cancelled or stale request must not leave behind a remembered rule.
			return
		}
		if remember != nil {
			remember()
		}
	})
	sess.SetAskUserFn(func(question string) (string, error) {
		return input.readLine(fmt.Sprintf("\n%s\n> ", question))
	})
}

func formatInteractivePermissionPrompt(req safety.PermissionRequest) string {
	return fmt.Sprintf("\nPermission request\n%s\n\n[y] Allow once  [n] Deny\n[s] Allow action for session  [p] Allow action for project\n[d] Block tool for session  [x] Block action for project\nChoice (default deny): ", safety.FormatPermissionDisplay(req.ToolName, req.Summary))
}
