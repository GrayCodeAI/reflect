//go:build !windows

package mcp

import (
	"os"
	"os/exec"
	"syscall"
)

// setCmdProcessGroup lets Close reach the server behind a launcher such as npx,
// uvx or a shell, and not only the launcher.
func setCmdProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func terminateProcessGroup(proc *os.Process) { _ = syscall.Kill(-proc.Pid, syscall.SIGTERM) }

func killProcessGroup(proc *os.Process) { _ = syscall.Kill(-proc.Pid, syscall.SIGKILL) }
