//go:build !windows

package procgroup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startsAnother runs a shell that starts a program in the background, notes
// its process id, and then runs script.
func startsAnother(ctx context.Context, t *testing.T, script string) (*exec.Cmd, func() int) {
	t.Helper()
	note := filepath.Join(t.TempDir(), "pid")
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 60 & echo $! > "+note+"; "+script)
	return cmd, func() int {
		for range 500 {
			raw, _ := os.ReadFile(note)
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				return pid
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the shell never started the other program")
		return 0
	}
}

func TestCancellingEndsWhatTheProgramStarted(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd, other := startsAnother(ctx, t, "sleep 60")
	done := make(chan error, 1)
	go func() {
		_, err := CombinedOutput(cmd)
		done <- err
	}()
	pid := other()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a cancelled program counts as finished")
		}
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("still waiting for the output of a cancelled program")
	}
	for range 500 {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Error("the program it started is still running")
}

// A script that starts a server and ends has done its work.
func TestAProgramMayLeaveAnotherRunning(t *testing.T) {
	cmd, other := startsAnother(t.Context(), t, "echo started")
	out, err := CombinedOutput(cmd)
	pid := other()
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	if err != nil || strings.TrimSpace(string(out)) != "started" {
		t.Errorf("%q, %v", out, err)
	}
	if syscall.Kill(pid, 0) != nil {
		t.Error("the other program was ended")
	}
}
