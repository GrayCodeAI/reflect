//go:build !windows

package cmd

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// lockedBuffer can be read while a program writes to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// gone waits until a program has ended.
func gone(t *testing.T, pid int) bool {
	t.Helper()
	for range 500 {
		if !alive(pid) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	return false
}

// diedOf is the signal that ended a program.
func diedOf(t *testing.T, program *exec.Cmd) syscall.Signal {
	t.Helper()
	_ = program.Wait()
	status, ok := program.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		t.Errorf("ended with %v, not by a signal", program.ProcessState)
		return 0
	}
	return status.Signal()
}

// The programs have process groups of their own: no signal for Reflect
// reaches them.
func TestASignalEndsWhatReflectRuns(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		// As nohup does.
		reflect := exec.Command("sh", "-c", `trap "" HUP; exec "$0"`, os.Args[0])
		if sig == syscall.SIGHUP {
			reflect = exec.Command(os.Args[0])
		}
		reflect.Env = append(os.Environ(), childEnv+"=waits for a program", "REFLECT_STATE_DIR="+t.TempDir())
		out, err := reflect.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := reflect.Start(); err != nil {
			t.Fatal(err)
		}
		line, _ := bufio.NewReader(out).ReadString('\n')
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			t.Fatal(err)
		}
		if sig != syscall.SIGHUP {
			_ = reflect.Process.Signal(syscall.SIGHUP)
			time.Sleep(200 * time.Millisecond)
			if !alive(pid) {
				t.Error("a signal that is ignored ended the program")
			}
		}
		_ = reflect.Process.Signal(sig)
		if got := diedOf(t, reflect); got != sig {
			t.Errorf("died of %v, not %v", got, sig)
		}
		if !gone(t, pid) {
			t.Errorf("%v left the program running", sig)
		}
	}
}

func TestAnInterruptedRunIsSaved(t *testing.T) {
	provider := scriptedProvider(t)
	for _, c := range []struct {
		name string
		args []string
		runs bool // a command of the model
		sig  syscall.Signal
		next []string // goes on with the session in place of %s
	}{
		{"exec during a command", []string{"exec", "--auto", "yolo", "SLEEP now"}, true, syscall.SIGINT, []string{"exec", "--resume", "%s", "go on"}},
		{"exec during an answer", []string{"exec", "SLOW answer"}, false, syscall.SIGTERM, []string{"exec", "--resume", "%s", "go on"}},
		{"print during an answer", []string{"-p", "SLOW answer"}, false, syscall.SIGINT, []string{"--resume", "%s", "-p", "go on"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := cliProject(t, provider)
			reflect := run(t.Context(), c.args...)
			var out, errs lockedBuffer
			reflect.Stdout, reflect.Stderr = &out, &errs
			if err := reflect.Start(); err != nil {
				t.Fatal(err)
			}
			pid := 0
			for range 3000 {
				raw, _ := os.ReadFile(filepath.Join(reflect.Dir, "pid"))
				pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
				if c.runs && pid != 0 || !c.runs && strings.Contains(out.String(), "All done.") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			_ = reflect.Process.Signal(c.sig)
			if got := diedOf(t, reflect); got != c.sig {
				t.Errorf("died of %v, not %v\n%s", got, c.sig, errs.String())
			}
			if c.runs && !gone(t, pid) {
				t.Error("the command goes on")
			}
			_, after, _ := strings.Cut(errs.String(), "--resume ")
			session, _, _ := strings.Cut(strings.TrimSpace(after), " ")
			session, _, _ = strings.Cut(session, "\n")
			if session == "" || !strings.Contains(errs.String(), "interrupted") {
				t.Fatalf("it says\n%s", errs.String())
			}
			next := append([]string(nil), c.next...)
			for i := range next {
				next[i] = strings.ReplaceAll(next[i], "%s", session)
			}
			var resumed bytes.Buffer
			again := run(t.Context(), next...)
			again.Stdout, again.Stderr = &resumed, &resumed
			if err := again.Run(); err != nil {
				t.Errorf("going on: %v\n%s", err, resumed.String())
			}
		})
	}
}
