//go:build !windows

package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func own(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// Terminate asks a program started with Start, and what it started, to end.
func Terminate(program *os.Process) error { return signal(program, syscall.SIGTERM) }

// Kill ends a program started with Start and what it started.
func Kill(program *os.Process) error { return signal(program, syscall.SIGKILL) }

func signal(program *os.Process, sig syscall.Signal) error {
	err := syscall.Kill(-program.Pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
