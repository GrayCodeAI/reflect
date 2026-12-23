//go:build windows

package procgroup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

func own(*exec.Cmd) {}

// Terminate does nothing: Windows cannot ask a program to end.
func Terminate(*os.Process) error { return nil }

// Kill ends a program started with Start and what it started.
func Kill(program *os.Process) error {
	if ended(program) {
		return os.ErrProcessDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// taskkill /T terminates descendants as well as the program. Resolve the
	// system executable explicitly rather than trusting a project PATH entry.
	taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	if err := exec.CommandContext(ctx, taskkill, "/PID", strconv.Itoa(program.Pid), "/T", "/F").Run(); err == nil { // #nosec G204 -- system taskkill with numeric PID
		return nil
	}
	return program.Kill()
}
