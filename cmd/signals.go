package cmd

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

// endSignals ask a program to end: Ctrl+C, kill, and a terminal that closes.
var endSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// interruption stops the running command, if that can end by itself.
var interruption struct {
	sync.Mutex
	stop context.CancelCauseFunc
}

// interruptible returns a context that ends when Reflect is told to end, for a
// command that then finishes by itself, for example to save its session. A
// second signal ends Reflect at once.
func interruptible(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := context.WithCancelCause(parent)
	interruption.Lock()
	interruption.stop = stop
	interruption.Unlock()
	return ctx, func() {
		interruption.Lock()
		interruption.stop = nil
		interruption.Unlock()
		stop(nil)
	}
}

// endOnSignals has a signal end the programs that Reflect runs along with
// Reflect. They have process groups of their own, so not even the terminal's
// Ctrl+C reaches them.
func endOnSignals() (stop func()) {
	signals := make(chan os.Signal, 1)
	for _, sig := range endSignals {
		// nohup, and shells with a job in the background, have some ignored.
		if !signal.Ignored(sig) {
			signal.Notify(signals, sig)
		}
	}
	go func() {
		for sig := range signals {
			interruption.Lock()
			stop := interruption.stop
			interruption.stop = nil
			interruption.Unlock()
			if stop == nil {
				procgroup.KillAll()
				endBy(sig)
			}
			stop(interrupted(sig))
		}
	}()
	return func() {
		signal.Stop(signals)
		close(signals)
	}
}

// interruptedBy is the failure of a run whose context a signal ended, or nil.
func interruptedBy(ctx context.Context) *ExitCodeError {
	var failure *ExitCodeError
	errors.As(context.Cause(ctx), &failure)
	return failure
}

func interrupted(sig os.Signal) *ExitCodeError {
	code := 1
	if number, ok := sig.(syscall.Signal); ok {
		code = 128 + int(number) // as shells report it
	}
	return &ExitCodeError{Code: code, Err: errors.New("interrupted"), signal: sig}
}

// endBy ends Reflect with a signal's default effect. A shell script goes on
// after a program that merely exits, whatever its code.
func endBy(sig os.Signal) {
	signal.Reset(sig)
	if self, err := os.FindProcess(os.Getpid()); err == nil && self.Signal(sig) == nil {
		time.Sleep(time.Second) // it does not come back
	}
	os.Exit(interrupted(sig).Code)
}
