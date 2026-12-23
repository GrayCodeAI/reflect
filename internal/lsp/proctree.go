package lsp

import (
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

// KillProcessTree terminates the command process and all its descendants.
func KillProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	err := procgroup.Kill(cmd.Process)
	if errors.Is(err, os.ErrProcessDone) {
		err = nil
	}
	go func() {
		_ = cmd.Wait()
	}()
	return err
}

// WaitForProcessQuiescence polls until the process exits or timeout expires.
func WaitForProcessQuiescence(pid int, timeout time.Duration) bool {
	if pid <= 0 {
		return true
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isProcessAlive(pid) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return !isProcessAlive(pid)
}
