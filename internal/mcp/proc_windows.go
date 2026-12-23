//go:build windows

package mcp

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

func setCmdProcessGroup(*exec.Cmd) {}

// terminateProcessGroup does nothing: Windows cannot ask a process to end.
func terminateProcessGroup(*os.Process) {}

func killProcessGroup(proc *os.Process) {
	if errors.Is(proc.Signal(syscall.Signal(0)), os.ErrProcessDone) {
		return // its id may belong to another process by now
	}
	// The full path, rather than what a project may have put on PATH.
	taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	_ = exec.Command(taskkill, "/PID", strconv.Itoa(proc.Pid), "/T", "/F").Run() // #nosec G204 -- system taskkill with numeric PID
}
