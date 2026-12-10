//go:build windows

package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// setCmdProcessGroup mirrors internal/tool's exec_windows helper.
func setCmdProcessGroup(cmd *exec.Cmd) {
	if cmd.Cancel != nil {
		cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	}
	cmd.WaitDelay = time.Second
}

func killProcessGroup(proc *os.Process) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	if err := exec.CommandContext(ctx, taskkill, "/PID", strconv.Itoa(proc.Pid), "/T", "/F").Run(); err == nil { // #nosec G204 -- system taskkill with numeric PID
		return nil
	}
	return proc.Kill()
}
