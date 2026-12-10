package cmd

import (
	"bufio"
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/contracts/policy"
	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/engine/safety"
)

func permissionTimeoutTestReq() safety.PermissionRequest {
	return safety.PermissionRequest{
		PermissionRequest: policy.PermissionRequest{ToolName: "Bash", Summary: "git status"},
		Response:          make(chan bool, 1),
	}
}

// runPermissionPromptLine calls answerPermissionPrompt with a watchdog
// so a regression to unbounded blocking fails fast instead of hanging
// the suite, and returns the resolved response.
func runPermissionPromptLine(t *testing.T, sess *engine.Session, input promptInput, req safety.PermissionRequest, ctx context.Context) bool {
	t.Helper()
	done := make(chan struct{})
	go func() {
		answerPermissionPrompt(sess, input, req, ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("permission line prompt blocked past watchdog bound")
	}
	select {
	case allowed := <-req.Response:
		return allowed
	default:
		t.Fatal("permission prompt resolved no response")
		return false
	}
}

func TestPermissionPromptLineTimeoutDeniesTTYBranch(t *testing.T) {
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
	sess := engine.NewSession("test", "test-model", "system", nil)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	allowed := runPermissionPromptLine(t, sess, input, permissionTimeoutTestReq(), ctx)
	elapsed := time.Since(start)

	if allowed {
		t.Fatal("timeout must deny (fail-closed), got allow")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("timeout took %v, want prompt expiry near the 50ms deadline", elapsed)
	}
	if !unblocked.Load() {
		t.Fatal("expiry must invoke unblock (tty close) so the reader goroutine exits")
	}
}

func TestPermissionPromptLineTimeoutDeniesStdinBranch(t *testing.T) {
	// stdin-terminal shape: unblock is nil — stdin is never closed. The
	// prompt still denies at the deadline; the reader goroutine is
	// abandoned blocked in ReadString (the documented tradeoff on
	// readLineCtx, identical to the consent path). Closing the pipe
	// here is test cleanup only, releasing that goroutine.
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()
	input := promptInput{
		reader: bufio.NewReader(pr),
		close:  func() {},
	}
	sess := engine.NewSession("test", "test-model", "system", nil)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	allowed := runPermissionPromptLine(t, sess, input, permissionTimeoutTestReq(), ctx)
	if allowed {
		t.Fatal("stdin-branch timeout must deny (fail-closed), got allow")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout took %v, want prompt expiry near the 50ms deadline", elapsed)
	}
}

func TestPermissionPromptLineInTimeAnswersUnchanged(t *testing.T) {
	for _, tc := range []struct {
		answer string
		want   bool
	}{
		{"y\n", true},
		{"yes\n", true},
		{"Y\n", true},
		{"n\n", false},
		{"no\n", false},
		{"\n", false}, // default deny, as before
	} {
		sess := engine.NewSession("test", "test-model", "system", nil)
		input := promptInput{reader: bufio.NewReader(strings.NewReader(tc.answer)), close: func() {}}
		allowed := runPermissionPromptLine(t, sess, input, permissionTimeoutTestReq(), context.Background())
		if allowed != tc.want {
			t.Fatalf("answer %q: allowed=%v, want %v", tc.answer, allowed, tc.want)
		}
	}
}

func TestPermissionPromptLineReadErrorDenies(t *testing.T) {
	// No interactive reader: readLineCtx returns
	// errNoInteractivePromptInput and the existing error branch must
	// resolve deny, never allow.
	sess := engine.NewSession("test", "test-model", "system", nil)
	input := promptInput{close: func() {}}
	allowed := runPermissionPromptLine(t, sess, input, permissionTimeoutTestReq(), context.Background())
	if allowed {
		t.Fatal("read error must deny (fail-closed), got allow")
	}
}

// TestConfigureInteractivePromptsPermissionPromptHonorsRequestCtx
// drives the production PermissionFn wiring: its
// WithTimeout(req.Context, interactivePromptTimeout) must let a
// short parent deadline (or cancellation) win well before 5 minutes
// and deny through the tty-branch unblock.
func TestConfigureInteractivePromptsPermissionPromptHonorsRequestCtx(t *testing.T) {
	for _, tc := range []struct {
		name        string
		makeCtx     func(t *testing.T) context.Context
		wantUnblock bool
	}{
		{"parent deadline", func(t *testing.T) context.Context {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			t.Cleanup(cancel)
			return ctx
		}, true},
		// Already-cancelled parent: readLineCtx returns ctx.Err()
		// before spawning the reader goroutine, so unblock must not
		// fire (nothing was started).
		{"parent cancelled", func(t *testing.T) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			cancel()
			return ctx
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			sess := engine.NewSession("test", "test-model", "system", nil)
			configureInteractivePrompts(sess, input)

			req := permissionTimeoutTestReq()
			req.Context = tc.makeCtx(t)
			fn := sess.PermSvc().PermissionFn()
			done := make(chan struct{})
			go func() {
				fn(req)
				close(done)
			}()
			start := time.Now()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("permission prompt blocked past watchdog bound despite dead parent ctx")
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("dead parent ctx took %v to deny, want near-immediate", elapsed)
			}
			select {
			case allowed := <-req.Response:
				if allowed {
					t.Fatal("dead parent ctx must deny (fail-closed), got allow")
				}
			default:
				t.Fatal("permission prompt resolved no response")
			}
			if unblocked.Load() != tc.wantUnblock {
				t.Fatalf("unblock fired=%v, want %v", unblocked.Load(), tc.wantUnblock)
			}
		})
	}
}
