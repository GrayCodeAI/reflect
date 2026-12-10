package cmd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
)

var consentTimeoutTestReq = extensionconsent.Request{ID: "plugin:demo", Capabilities: consentCapsV2, Changed: true}

// runPromptConsentLine calls promptConsentLine with a watchdog so a
// regression to unbounded blocking fails fast instead of hanging the suite.
func runPromptConsentLine(t *testing.T, ctx context.Context, input promptInput) (bool, error) {
	t.Helper()
	type res struct {
		ok  bool
		err error
	}
	done := make(chan res, 1)
	go func() {
		ok, err := promptConsentLine(ctx, consentTimeoutTestReq, input)
		done <- res{ok, err}
	}()
	select {
	case r := <-done:
		return r.ok, r.err
	case <-time.After(10 * time.Second):
		t.Fatal("consent line prompt blocked past watchdog bound")
		return false, nil
	}
}

func TestPromptConsentLineTimeoutDeniesAndUnblocks(t *testing.T) {
	// /dev/tty-branch shape: a reader that never yields a line, plus an
	// unblock hook that closes it (io.Pipe reader close fails the read,
	// exactly like closing /dev/tty).
	pr, pw := io.Pipe()
	defer pw.Close()
	var unblocked atomic.Bool
	input := promptInput{
		reader: bufio.NewReader(pr),
		close:  func() {},
		unblock: func() {
			unblocked.Store(true)
			_ = pr.Close()
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	ok, err := runPromptConsentLine(t, ctx, input)
	elapsed := time.Since(start)

	if err != nil || ok {
		t.Fatalf("timeout deny: ok=%v err=%v, want (false, nil)", ok, err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("timeout took %v, want prompt expiry near the 50ms deadline", elapsed)
	}
	if !unblocked.Load() {
		t.Fatal("expiry must invoke unblock (tty close) so the reader goroutine exits")
	}
}

func TestPromptConsentLineStdinBranchTimeoutAbandonsReader(t *testing.T) {
	// stdin-terminal shape: unblock is nil — stdin is never closed. The
	// prompt still denies at the deadline; the reader goroutine is
	// abandoned blocked (documented in readLineCtx).
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close() // cleanup: releases the abandoned goroutine at test end
	input := promptInput{
		reader: bufio.NewReader(pr),
		close:  func() {},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	ok, err := runPromptConsentLine(t, ctx, input)
	if err != nil || ok {
		t.Fatalf("stdin-branch timeout: ok=%v err=%v, want (false, nil)", ok, err)
	}
}

func TestPromptConsentLineInTimeAnswersUnchanged(t *testing.T) {
	for _, tc := range []struct {
		answer string
		want   bool
	}{
		{"y\n", true},
		{"yes\n", true},
		{"n\n", false},
		{"\n", false}, // default deny, as before
	} {
		pr, pw := io.Pipe()
		input := promptInput{reader: bufio.NewReader(pr), close: func() { _ = pw.Close() }}
		go func() {
			_, _ = pw.Write([]byte(tc.answer))
		}()
		ok, err := runPromptConsentLine(t, context.Background(), input)
		if err != nil || ok != tc.want {
			t.Fatalf("answer %q: ok=%v err=%v, want ok=%v", tc.answer, ok, err, tc.want)
		}
		_ = pr.Close()
	}
}

func TestPromptConsentLineCancelledCtxPropagates(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()
	input := promptInput{reader: bufio.NewReader(pr), close: func() {}}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled before the prompt
	ok, err := runPromptConsentLine(t, ctx, input)
	if ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx: ok=%v err=%v, want (false, context.Canceled)", ok, err)
	}
}

func TestTUIConsentPrompterPreProgramFallbackAppliesTimeout(t *testing.T) {
	origTerminal := terminalConsentPrompt
	var deadline time.Time
	var haveDeadline bool
	terminalConsentPrompt = func(ctx context.Context, got extensionconsent.Request) (bool, error) {
		deadline, haveDeadline = ctx.Deadline()
		return true, nil
	}
	t.Cleanup(func() { terminalConsentPrompt = origTerminal })

	prompter := tuiExtensionConsentPrompter(&progRef{})
	ok, err := prompter(context.Background(), consentTimeoutTestReq)
	if err != nil || !ok {
		t.Fatalf("pre-program fallback: ok=%v err=%v", ok, err)
	}
	if !haveDeadline {
		t.Fatal("fallback ctx carries no deadline; the line prompt would block forever")
	}
	// Deadline must be ~interactivePromptTimeout out: not already expired,
	// not unbounded.
	if d := time.Until(deadline); d <= 0 || d > interactivePromptTimeout+time.Minute || d < interactivePromptTimeout-time.Minute {
		t.Fatalf("fallback deadline is %v out, want ≈%v", d, interactivePromptTimeout)
	}
}
