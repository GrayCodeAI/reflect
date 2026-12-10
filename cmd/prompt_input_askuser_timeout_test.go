package cmd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine"
)

// runAskUserLineCtx calls askUserLineCtx with a watchdog so a regression to
// unbounded blocking fails fast instead of hanging the suite.
func runAskUserLineCtx(t *testing.T, input promptInput, question string, ctx context.Context) (string, error) {
	t.Helper()
	type result struct {
		answer string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		answer, err := askUserLineCtx(input, question, ctx)
		done <- result{answer, err}
	}()
	select {
	case r := <-done:
		return r.answer, r.err
	case <-time.After(10 * time.Second):
		t.Fatal("ask-user line prompt blocked past watchdog bound")
		return "", nil
	}
}

func TestAskUserLineTimeoutDeniesTTYBranch(t *testing.T) {
	// /dev/tty-branch shape (mirrors the permission timeout test): a
	// never-yielding reader plus an unblock hook that closes it.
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
	answer, err := runAskUserLineCtx(t, input, "Which option?", ctx)
	elapsed := time.Since(start)

	if answer != "" {
		t.Fatalf("timeout must return empty answer (fail-safe), got %q", answer)
	}
	if !errors.Is(err, errAskUserTimedOut) {
		t.Fatalf("timeout error = %v, want %v (TUI parity)", err, errAskUserTimedOut)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("timeout took %v, want expiry near the 50ms deadline", elapsed)
	}
	if !unblocked.Load() {
		t.Fatal("expiry must invoke unblock (tty close) so the reader goroutine exits")
	}
}

func TestAskUserLineTimeoutStdinBranch(t *testing.T) {
	// stdin-terminal shape: unblock is nil — stdin is never closed. The
	// prompt still returns the timeout error at the deadline; the reader
	// goroutine abandonment is the documented readLineCtx tradeoff.
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close() // test cleanup only, releasing the abandoned goroutine
	input := promptInput{
		reader: bufio.NewReader(pr),
		close:  func() {},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	answer, err := runAskUserLineCtx(t, input, "Which option?", ctx)
	if answer != "" {
		t.Fatalf("stdin-branch timeout must return empty answer, got %q", answer)
	}
	if !errors.Is(err, errAskUserTimedOut) {
		t.Fatalf("stdin-branch timeout error = %v, want %v", err, errAskUserTimedOut)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout took %v, want expiry near the 50ms deadline", elapsed)
	}
}

func TestAskUserLineInTimeAnswersUnchanged(t *testing.T) {
	for _, tc := range []struct {
		answer string
		want   string
	}{
		{"hello world\n", "hello world"},
		{"  padded answer  \n", "padded answer"}, // readLineCtx trims, as readLine did
		{"\n", ""},                               // empty in-time answer stays empty, no error
		{"y\n", "y"},
	} {
		input := promptInput{reader: bufio.NewReader(strings.NewReader(tc.answer)), close: func() {}}
		got, err := runAskUserLineCtx(t, input, "Question?", context.Background())
		if err != nil {
			t.Fatalf("answer %q: unexpected error %v", tc.answer, err)
		}
		if got != tc.want {
			t.Fatalf("answer %q: got %q, want %q", tc.answer, got, tc.want)
		}
	}
}

func TestAskUserLineReadError(t *testing.T) {
	// No interactive reader: the existing error propagates unchanged.
	input := promptInput{close: func() {}}
	answer, err := runAskUserLineCtx(t, input, "Question?", context.Background())
	if answer != "" {
		t.Fatalf("read error must return empty answer, got %q", answer)
	}
	if !errors.Is(err, errNoInteractivePromptInput) {
		t.Fatalf("read error = %v, want %v", err, errNoInteractivePromptInput)
	}
}

// TestConfigureInteractivePromptsAskUserWiring drives the production
// SetAskUserFn wiring: an in-time answer resolves through askUserLine, and
// a nil-reader input surfaces the read error (never a hang, never an
// approving answer).
func TestConfigureInteractivePromptsAskUserWiring(t *testing.T) {
	sess := engine.NewSession("test", "test-model", "system", nil)
	input := promptInput{reader: bufio.NewReader(strings.NewReader("the answer\n")), close: func() {}}
	configureInteractivePrompts(sess, input)

	ask := sess.PermSvc().AskUserFn()
	if ask == nil {
		t.Fatal("configureInteractivePrompts must wire AskUserFn")
	}
	answer, err := ask("Which option?")
	if err != nil {
		t.Fatalf("in-time ask-user error = %v, want nil", err)
	}
	if answer != "the answer" {
		t.Fatalf("in-time ask-user answer = %q, want %q", answer, "the answer")
	}

	sess2 := engine.NewSession("test", "test-model", "system", nil)
	configureInteractivePrompts(sess2, promptInput{close: func() {}})
	answer, err = sess2.PermSvc().AskUserFn()("Which option?")
	if answer != "" {
		t.Fatalf("no-reader ask-user must return empty, got %q", answer)
	}
	if !errors.Is(err, errNoInteractivePromptInput) {
		t.Fatalf("no-reader ask-user error = %v, want %v", err, errNoInteractivePromptInput)
	}
}
