//go:build linux

package sshworkspace

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func validateArgv(argv []string) error {
	if len(argv) == 0 || len(argv) > 64 || strings.TrimSpace(argv[0]) == "" {
		return errors.New("supply a nonempty command argv of at most 64 strings")
	}
	total := 0
	for _, a := range argv {
		if strings.ContainsRune(a, 0) {
			return errors.New("invalid command argument")
		}
		total += len(a)
	}
	if total > 8192 {
		return errors.New("command argv exceeds 8 KiB")
	}
	return nil
}

func sandboxArgs(argv []string) []string {
	args := []string{
		"--as=1073741824", "--cpu=10", "--fsize=8388608", "--nproc=128", "--nofile=128", "--", "/usr/bin/bwrap",
		"--unshare-all", "--unshare-user", "--unshare-net", "--unshare-pid", "--disable-userns", "--die-with-parent", "--new-session", "--cap-drop", "ALL",
		"--clearenv", "--setenv", "PATH", "/usr/bin:/bin", "--setenv", "HOME", "/tmp", "--setenv", "TMPDIR", "/tmp",
		"--ro-bind", "/usr/bin", "/usr/bin", "--ro-bind", "/usr/lib", "/usr/lib", "--ro-bind-try", "/usr/lib64", "/usr/lib64",
		"--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64",
		"--proc", "/proc", "--dev", "/dev", "--size", "33554432", "--tmpfs", "/tmp",
		"--ro-bind-fd", "3", "/workspace", "--seccomp", "4", "--chdir", "/workspace", "--",
	}
	return append(args, argv...)
}

// Network namespaces alone still allow connections to named Unix sockets in
// bind-mounted directories. Pass this native-ABI filter to Bubblewrap so a
// workspace socket cannot grant access to an external daemon. Other syscall
// ABIs are rejected, including x32 and compatibility binaries.
func networkFilter() (*os.File, error) {
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return nil, errors.New("SSH command isolation supports Linux amd64 and arm64")
	}
	st := func(code uint16, k uint32) unix.SockFilter { return unix.SockFilter{Code: code, K: k} }
	jump := func(k uint32, jt, jf uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: k, Jt: jt, Jf: jf}
	}
	bpf := []unix.SockFilter{
		st(unix.BPF_LD|unix.BPF_W|unix.BPF_ABS, 4), jump(arch, 1, 0), st(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_KILL_PROCESS), st(unix.BPF_LD|unix.BPF_W|unix.BPF_ABS, 0),
		{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: 0x40000000, Jf: 1},
		st(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_KILL_PROCESS),
	}
	for _, nr := range []int{unix.SYS_SOCKET, unix.SYS_CONNECT, unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER} {
		bpf = append(bpf, jump(uint32(nr), 0, 1), st(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_ERRNO|uint32(unix.EPERM)))
	}
	bpf = append(bpf, st(unix.BPF_RET|unix.BPF_K, unix.SECCOMP_RET_ALLOW))
	fd, err := unix.MemfdCreate("reflect-command-filter", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "filter")
	if err = binary.Write(f, binary.NativeEndian, bpf); err == nil {
		_, err = f.Seek(0, 0)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func runSandbox(ctx context.Context, root *os.File, argv []string) (Result, error) {
	filter, err := networkFilter()
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = filter.Close() }()
	cmd := exec.CommandContext(ctx, "/usr/bin/prlimit", sandboxArgs(argv)...) // #nosec G204 -- fixed sandbox launcher; program argv follows the isolated runtime's option terminator.
	cmd.ExtraFiles = []*os.File{root, filter}
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	var output boundedBuffer
	output.limit = maxOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err = cmd.Run()
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if err != nil {
		var ec *exec.ExitError
		if !errors.As(err, &ec) || bytes.HasPrefix(output.Bytes(), []byte("bwrap:")) || bytes.HasPrefix(output.Bytes(), []byte("prlimit:")) {
			return Result{}, fmt.Errorf("SSH sandbox unavailable: %w: %s", err, strings.TrimSpace(output.String()))
		}
	}
	code := cmd.ProcessState.ExitCode()
	return Result{Text: output.String(), ExitCode: &code, Truncated: output.truncated}, nil
}
