// Package procgroup runs programs that may start others, such as a shell or
// `go test`. Cancelling an exec.Cmd ends only the program itself: what it
// started lives on, and as long as that holds on to the output, Wait does not
// return either.
package procgroup

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"slices"
	"sync"
	"syscall"
	"time"
)

// drain is how long the output of a program that ended may stay open.
const drain = time.Second

// running are the programs started here that may still run.
var running struct {
	sync.Mutex
	programs []*os.Process
}

// Start is cmd.Start for a program that gets a process group of its own. The
// end of its context ends the whole group, and so does KillAll.
func Start(cmd *exec.Cmd) error {
	own(cmd)
	if cmd.Cancel != nil {
		cmd.Cancel = func() error { return Kill(cmd.Process) }
	}
	cmd.WaitDelay = drain
	if err := cmd.Start(); err != nil {
		return err
	}
	running.Lock()
	defer running.Unlock()
	running.programs = append(slices.DeleteFunc(running.programs, ended), cmd.Process)
	return nil
}

// Run is cmd.Run with Start. A program that ended well but left another one
// running, which still holds its output, has succeeded.
func Run(cmd *exec.Cmd) error {
	if err := Start(cmd); err != nil {
		return err
	}
	if err := cmd.Wait(); !errors.Is(err, exec.ErrWaitDelay) {
		return err
	}
	return nil
}

// CombinedOutput is cmd.CombinedOutput with Run.
func CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := Run(cmd)
	return out.Bytes(), err
}

// KillAll ends all programs started here that still run, with what they
// started. It is for the end of Reflect: nothing else reaches them, not even
// the terminal's Ctrl+C.
func KillAll() {
	running.Lock()
	defer running.Unlock()
	for _, program := range running.programs {
		if !ended(program) {
			_ = Kill(program)
		}
	}
	running.programs = nil
}

// ended reports whether a program is gone and was waited for. From then on its
// id may belong to another one.
func ended(program *os.Process) bool {
	return errors.Is(program.Signal(syscall.Signal(0)), os.ErrProcessDone)
}
