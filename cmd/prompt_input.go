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

// errAskUserTimedOut mirrors the TUI ask-user host's timeout error text
// (cmd/chat.go SetAskUserFn: "question timed out").
var errAskUserTimedOut = errors.New("question timed out")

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
		// The engine calls PromptFn synchronously before its own
		// 5-minute select (permission_engine.go promptDecisionWithSummary),
		// so that select is unreachable while this prompt blocks in a
		// bare read. Bound the read here with the same
		// interactivePromptTimeout the TUI card uses, parented on the
		// request ctx so caller cancellation/deadline still wins. A
		// nil request ctx (direct test/EvaluateTool-shaped calls)
		// normalizes to Background so WithTimeout cannot panic.
		ctx := req.Context
		if ctx == nil {
			ctx = context.Background()
		}
		promptCtx, cancel := context.WithTimeout(ctx, interactivePromptTimeout)
		defer cancel()
		answerPermissionPrompt(sess, input, req, promptCtx)
	})
	if input.reader == nil {
		sess.PermSvc().SetPermissionFn(nil) // nobody to ask
	}
	sess.SetAskUserFn(func(question string) (string, error) {
		return askUserLine(input, question)
	})
}

// askUserLine reads one line-mode ask-user answer bounded by
// interactivePromptTimeout — the same 5-minute bound the TUI host applies
// (cmd/chat.go SetAskUserFn, cmd/chat_update_prompts.go askUser timeout).
// AskUserFn carries no ctx in its signature, so the timeout is parented on
// Background; expiry returns ("", errAskUserTimedOut). Callers fail closed
// on error (skill-distillation and hierarchy approvers deny; the
// AskUserQuestion tool surfaces the error), so a timeout yields an empty
// answer, never a hang and never an approval. Split into askUserLineCtx so
// tests can inject a short deadline over a fake promptInput.
func askUserLine(input promptInput, question string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), interactivePromptTimeout)
	defer cancel()
	return askUserLineCtx(input, question, ctx)
}

// askUserLineCtx is askUserLine over an explicit ctx. The stdin-branch
// goroutine abandonment documented on readLineCtx applies unchanged: on
// expiry the tty branch closes the tty and frees the reader, while the
// stdin branch leaves one goroutine blocked in ReadString(os.Stdin) —
// stdin is never closed — and later input may be consumed by it. The
// caller still returns at the deadline, fail-closed.
func askUserLineCtx(input promptInput, question string, ctx context.Context) (string, error) {
	answer, err := input.readLineCtx(ctx, fmt.Sprintf("\n%s\n> ", question))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errAskUserTimedOut
		}
		return "", err
	}
	return answer, nil
}

// answerPermissionPrompt reads one line-mode permission answer over
// input, honoring ctx via readLineCtx, and resolves req exactly once.
// Any read error — ctx deadline (the interactivePromptTimeout bound
// applied by configureInteractivePrompts), caller cancellation, IO
// error, or no interactive input — takes the deny branch below:
// resolvePermissionResponse(false) is the engine's only PromptFn
// error signal, and the engine maps it to DecisionDeny (fail-closed).
// The stdin-branch abandonment documented on readLineCtx applies
// unchanged: on expiry the reader goroutine stays blocked in
// ReadString(os.Stdin) because stdin is never closed — and unlike
// consent, this input is session-shared, so a later prompt's read
// races the abandoned goroutine for typed input (accepted residual
// risk; the tty branch instead closes the shared tty, after which
// later prompts fail closed on read error). Split from the
// PermissionFn closure so tests can inject a short ctx and a fake
// promptInput, mirroring promptConsentLine. Ask-user is bounded the
// same way via askUserLine (its signature carries no ctx, so it parents
// interactivePromptTimeout on Background); confirmDestructive
// deliberately keeps the unbounded readLine (a user-invoked CLI
// confirmation, not a mid-turn prompt).
func answerPermissionPrompt(sess *engine.Session, input promptInput, req safety.PermissionRequest, ctx context.Context) {
	answer, err := input.readLineCtx(ctx, formatInteractivePermissionPrompt(sess, req))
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
}

// permissionPromptBody describes the whole call that req asks about, so that
// nobody approves something they weren't shown.
func permissionPromptBody(sess *engine.Session, req safety.PermissionRequest) string {
	action := req.Summary
	if sess != nil && len(req.Args) > 0 {
		if input, _ := sess.Tools().RedactedInput(req.ToolName, req.Args); len(input) > 0 {
			action = safety.ActionText(req.ToolName, input)
		}
	}
	return safety.FormatPermissionDisplay(req.ToolName, action)
}

func formatInteractivePermissionPrompt(sess *engine.Session, req safety.PermissionRequest) string {
	return fmt.Sprintf("\nPermission request\n%s\n\n[y] Allow once  [n] Deny\n[s] Allow action for session  [p] Allow action for project\n[d] Block tool for session  [x] Block action for project\nChoice (default deny): ", permissionPromptBody(sess, req))
}
