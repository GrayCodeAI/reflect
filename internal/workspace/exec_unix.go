//go:build !windows

package workspace

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

// setCmdProcessGroup mirrors internal/tool's exec_unix helper: own process
// group + Cancel kills the tree, so timed-out Exec/Start cannot orphan
// grandchildren holding the output pipes.
func setCmdProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cmd.Cancel != nil {
		cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	}
	cmd.WaitDelay = time.Second
}

func killProcessGroup(proc *os.Process) error {
	err := syscall.Kill(-proc.Pid, syscall.SIGKILL)
	if err == syscall.ESRCH {
		return os.ErrProcessDone
	}
	return err
}
