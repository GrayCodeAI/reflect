//go:build linux

package sshworkspace

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestSSHWorkspaceTransport(t *testing.T) {
	if root := os.Getenv("REFLECT_TEST_SSH_SUBSYSTEM"); root != "" {
		h, c, err := OpenHelper(root, true, false)
		if err == nil {
			err = Serve(context.Background(), os.Stdin, os.Stdout, h)
			_ = c.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	c, err := NewClient("test-checkout")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "-oProxyCommand=bad", "user@example.org", "127.0.0.1", "two words"} {
		if _, err := NewClient(bad); err == nil {
			t.Fatalf("accepted non-alias %q", bad)
		}
	}
	c.start = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		joined := strings.Join(args, " ")
		if name != "ssh" || !strings.HasSuffix(joined, "-- test-checkout reflect-workspace") || !slices.Contains(args, "StrictHostKeyChecking=yes") || !slices.Contains(args, "BatchMode=yes") || !slices.Contains(args, "ForwardAgent=no") || !slices.Contains(args, "ClearAllForwardings=yes") || !slices.Contains(args, "-s") {
			t.Fatalf("unexpected SSH invocation %s %s", name, joined)
		}
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSSHWorkspaceTransport$")
		cmd.Env = append(os.Environ(), "REFLECT_TEST_SSH_SUBSYSTEM="+dir, "GORACE=atexit_sleep_ms=0")
		return cmd
	}
	if _, err := c.Call(t.Context(), "read", Input{Path: "file"}); err == nil {
		t.Fatal("used an unopened connection")
	}
	hello, err := c.Call(t.Context(), "hello", Input{})
	if err != nil || hello.Workspace == "" || !hello.CanWrite || hello.CanRun {
		t.Fatalf("hello %+v %v", hello, err)
	}
	src, expected := "package project\n", ""
	w, err := c.Call(t.Context(), "write", Input{Path: "file.go", Text: &src, Expected: &expected})
	if err != nil || w.Digest == "" {
		t.Fatalf("write %+v %v", w, err)
	}
	got, err := c.Call(t.Context(), "read", Input{Path: "file.go"})
	if err != nil || got.Text != src || got.Digest != w.Digest {
		t.Fatalf("read %+v %v", got, err)
	}
	list, err := c.Call(t.Context(), "list", Input{})
	if err != nil || len(list.Entries) != 1 || list.Entries[0].Name != "file.go" {
		t.Fatalf("list %+v %v", list, err)
	}
	if _, err := c.Call(t.Context(), "write", Input{Path: "file.go", Text: &src, Expected: &expected}); err == nil {
		t.Fatal("accepted stale digest")
	}
	dir = t.TempDir()
	if _, err := c.Call(t.Context(), "list", Input{}); err == nil {
		t.Fatal("silently switched workspace under existing session")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Call(ctx, "hello", Input{}); err == nil {
		t.Fatal("cancelled transport ran")
	}
}

func TestSSHHelperRootAndConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	handle, c, err := OpenHelper(dir, true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	hello, err := handle(t.Context(), "hello", Input{})
	if err != nil {
		t.Fatal(err)
	}
	in := func(p string) Input { return Input{Path: p, workspace: hello.Workspace} }
	outside := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "symlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(dir, "hardlink")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../private", "/etc/passwd", "symlink", "hardlink", ".git/config", "a/../../file"} {
		if _, err := handle(t.Context(), "read", in(p)); err == nil {
			t.Errorf("read outside allowed regular files: %q", p)
		}
		q := in(p)
		content, expected := "new", ""
		q.Text, q.Expected = &content, &expected
		if _, err := handle(t.Context(), "write", q); err == nil {
			t.Errorf("wrote %q", p)
		}
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside" {
		t.Fatalf("changed external file: %s %v", got, err)
	}
	initial, expected := "first", ""
	q := in("file")
	q.Text, q.Expected = &initial, &expected
	v, err := handle(t.Context(), "write", q)
	if err != nil {
		t.Fatal(err)
	}
	q.Expected = &v.Digest
	results := make(chan error, 2)
	for _, text := range []string{"second", "other"} {
		go func(req Input) { req.Text = &text; _, err := handle(t.Context(), "write", req); results <- err }(q)
	}
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("competing writes: %v, %v", a, b)
	}
	if _, err := handle(t.Context(), "run", in(".")); err == nil {
		t.Fatal("commands ran with actions disabled")
	}
}

func TestSSHCommandSandboxAndSnapshot(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("remote"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	observed := 0
	h := &helper{root: f, id: "workspace", run: true, launch: func(ctx context.Context, copy *os.File, argv []string) (Result, error) {
		observed++
		if copy.Name() == dir || !slices.Equal(argv, []string{"cat", "README"}) {
			t.Fatalf("command did not get a private checkout and argv: %q %v", copy.Name(), argv)
		}
		if _, err := os.Stat(filepath.Join(copy.Name(), ".git")); !os.IsNotExist(err) {
			t.Fatal("private git metadata in snapshot")
		}
		data, err := os.ReadFile(filepath.Join(copy.Name(), "README"))
		if err != nil || string(data) != "remote" {
			t.Fatalf("snapshot read: %s %v", data, err)
		}
		return Result{Text: string(data)}, nil
	}}
	q := Input{workspace: h.id, Argv: []string{"cat", "README"}}
	r, err := h.handle(t.Context(), "run", q)
	if err != nil || r.Text != "remote" || observed != 1 {
		t.Fatalf("sandbox dispatch: %+v %v", r, err)
	}
	h.launch = func(ctx context.Context, _ *os.File, _ []string) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if _, err := h.handle(ctx, "run", q); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled sandbox: %v", err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, err := h.handle(t.Context(), "run", q); err == nil || !strings.Contains(err.Error(), "unsupported workspace") {
		t.Fatalf("snapshot followed a symlink: %v", err)
	}
	args := strings.Join(sandboxArgs([]string{"echo", "literal;argument"}), " ")
	for _, flag := range []string{"--unshare-net", "--unshare-pid", "--clearenv", "--cap-drop ALL", "--disable-userns", "--ro-bind-fd 3 /workspace", "--seccomp 4", "--size 33554432", "--cpu=10", "-- echo literal;argument"} {
		if !strings.Contains(args, flag) {
			t.Fatalf("sandbox missing %q: %s", flag, args)
		}
	}
	if err := os.Remove(filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	h.launch = runSandbox
	hello, err := h.handle(t.Context(), "hello", Input{})
	if err != nil {
		t.Fatal(err)
	}
	q.Argv = []string{"/bin/sh", "-c", "test ! -e /etc/passwd && test ! -w /workspace && cat README"}
	r, err = h.handle(t.Context(), "run", q)
	if hello.CanRun {
		if err != nil || r.ExitCode == nil || *r.ExitCode != 0 || r.Text != "remote" {
			t.Fatalf("enforcing sandbox failed: %+v %v", r, err)
		}
	} else if err == nil {
		t.Fatalf("unavailable sandbox executed command: %+v", r)
	}
}

func TestSSHDisconnectCancelsHelper(t *testing.T) {
	r, w := io.Pipe()
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- Serve(t.Context(), r, io.Discard, func(ctx context.Context, _ string, _ Input) (Result, error) {
			close(started)
			<-ctx.Done()
			return Result{}, ctx.Err()
		})
	}()
	if err := json.NewEncoder(w).Encode(request{Version: Version, Watch: true, Op: "run"}); err != nil {
		t.Fatal(err)
	}
	<-started
	_ = w.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("SSH disconnect kept the helper running")
	}
	b := &boundedBuffer{limit: 10}
	if _, err := io.Copy(b, bytes.NewBufferString(strings.Repeat("a", 100))); err != nil || !b.truncated || len(b.Bytes()) != 10 {
		t.Fatalf("unbounded process output: %d %v", len(b.Bytes()), err)
	}
}

// Exercise the actual kernel seccomp program independently of user-namespace
// availability. The fixture confines only its OS thread and opens no connections.
func TestSSHNetworkFilterDeniesSockets(t *testing.T) {
	if os.Getenv("REFLECT_TEST_SSH_FILTER") == "1" {
		runtime.LockOSThread()
		filter, err := networkFilter()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(filter)
		if err != nil {
			t.Fatal(err)
		}
		code := make([]unix.SockFilter, len(raw)/8)
		if err := binary.Read(bytes.NewReader(raw), binary.NativeEndian, code); err != nil {
			t.Fatal(err)
		}
		program := unix.SockFprog{Len: uint16(len(code)), Filter: &code[0]}
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&program))); errno != 0 {
			t.Fatal(errno)
		}
		runtime.KeepAlive(code)
		for _, family := range []int{unix.AF_UNIX, unix.AF_INET} {
			if fd, err := unix.Socket(family, unix.SOCK_STREAM, 0); !errors.Is(err, unix.EPERM) {
				if fd >= 0 {
					_ = unix.Close(fd)
				}
				t.Fatalf("socket filter on family %d returned %v", family, err)
			}
		}
		if _, err := os.Stat("/"); err != nil {
			t.Fatal(err)
		}
		return
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("process isolation requires amd64 or arm64")
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSSHNetworkFilterDeniesSockets$")
	cmd.Env = append(os.Environ(), "REFLECT_TEST_SSH_FILTER=1", "GORACE=atexit_sleep_ms=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seccomp fixture: %v %s", err, out)
	}
}
