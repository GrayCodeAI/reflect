package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLocalWorkspaceConformance(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sub", "a.txt"), "hello")
	ws, err := NewLocalAt(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	var _ Workspace = ws
	ctx := context.Background()

	// Exec: success and non-zero exit-as-data.
	res, err := ws.Exec(ctx, "echo out; echo err >&2", ExecOptions{})
	if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, "out") || !strings.Contains(res.Stderr, "err") {
		t.Fatalf("exec ok: %+v err=%v", res, err)
	}
	res, err = ws.Exec(ctx, "exit 3", ExecOptions{})
	if err != nil || res.ExitCode != 3 {
		t.Fatalf("exec nonzero should be data, not error: %+v err=%v", res, err)
	}
	// Exec in confined subdir.
	res, err = ws.Exec(ctx, "cat a.txt", ExecOptions{Dir: "sub"})
	if err != nil || !strings.Contains(res.Stdout, "hello") {
		t.Fatalf("exec dir: %+v err=%v", res, err)
	}

	// List + Stat.
	entries, err := ws.List(ctx, "sub")
	if err != nil || len(entries) != 1 || entries[0].Name != "a.txt" || entries[0].IsDir {
		t.Fatalf("list: %+v err=%v", entries, err)
	}
	info, err := ws.Stat(ctx, "sub/a.txt")
	if err != nil || info.IsDir || info.Size != 5 {
		t.Fatalf("stat: %+v err=%v", info, err)
	}

	// Upload (local side inside root) then Download back out (inside root).
	writeFile(t, filepath.Join(root, "host", "up.txt"), "payload")
	if err := ws.Upload(ctx, filepath.Join(root, "host", "up.txt"), "copied/up.txt"); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := ws.Download(ctx, "copied/up.txt", filepath.Join(root, "host", "down.txt")); err != nil {
		t.Fatalf("download: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "host", "down.txt")); string(data) != "payload" {
		t.Fatalf("roundtrip content = %q", data)
	}

	// Start/Stop long-running + quick process output.
	h, err := ws.Start(ctx, "sleeper", "sleep 30", ExecOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := ws.Stop(ctx, h.ID); err != nil {
		t.Fatalf("stop: %v", err)
	}
	h2, err := ws.Start(ctx, "quick", "echo done", ExecOptions{})
	if err != nil {
		t.Fatalf("start quick: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		pi, perr := ws.ProcessOutput(h2.ID)
		if perr != nil {
			t.Fatal(perr)
		}
		if !pi.Running {
			if !strings.Contains(pi.Stdout, "done") {
				t.Fatalf("quick output = %q exit=%d", pi.Stdout, pi.ExitCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("quick process never finished")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLocalWorkspacePathEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on windows")
	}
	root := t.TempDir()
	outside := t.TempDir()
	writeFile(t, filepath.Join(root, "inside.txt"), "in")
	writeFile(t, filepath.Join(outside, "secret.txt"), "secret")
	writeFile(t, filepath.Join(outside, "hostfile.txt"), "host")

	ws, err := NewLocalAt(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	ctx := context.Background()

	// ../ escapes on every remote-side operation.
	for name, fn := range map[string]func() error{
		"stat-dotdot":     func() error { _, e := ws.Stat(ctx, "../secret"); return e },
		"list-dotdot":     func() error { _, e := ws.List(ctx, ".."); return e },
		"download-dotdot": func() error { return ws.Download(ctx, "../secret.txt", "x.txt") },
		"upload-dest-dotdot": func() error {
			return ws.Upload(ctx, filepath.Join(root, "inside.txt"), "../evil.txt")
		},
		"exec-dir-dotdot": func() error { _, e := ws.Exec(ctx, "pwd", ExecOptions{Dir: ".."}); return e },
	} {
		if err := fn(); !errors.Is(err, ErrPathEscape) {
			t.Errorf("%s: want ErrPathEscape, got %v", name, err)
		}
	}

	// Local side outside root+allowed is also refused.
	if err := ws.Upload(ctx, filepath.Join(outside, "hostfile.txt"), "copied.txt"); !errors.Is(err, ErrPathEscape) {
		t.Errorf("upload src outside: want ErrPathEscape, got %v", err)
	}
	if err := ws.Download(ctx, "inside.txt", filepath.Join(outside, "stolen.txt")); !errors.Is(err, ErrPathEscape) {
		t.Errorf("download dst outside: want ErrPathEscape, got %v", err)
	}

	// Symlink inside the tree pointing outside must not be followed out.
	link := filepath.Join(root, "escape-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := ws.Stat(ctx, "escape-link/secret.txt"); !errors.Is(err, ErrPathEscape) {
		t.Errorf("symlink stat escape: want ErrPathEscape, got %v", err)
	}
	if err := ws.Download(ctx, "escape-link/secret.txt", "stolen.txt"); !errors.Is(err, ErrPathEscape) {
		t.Errorf("symlink download escape: want ErrPathEscape, got %v", err)
	}
	if _, err := ws.Exec(ctx, "cat secret.txt", ExecOptions{Dir: "escape-link"}); !errors.Is(err, ErrPathEscape) {
		t.Errorf("symlink exec-dir escape: want ErrPathEscape, got %v", err)
	}

	// Granting the outside dir as an allowed directory permits the local
	// side (mirrors the file tools' --add-dir behaviour) while the remote
	// side stays confined.
	ws2, err := NewLocal(LocalOptions{Root: root, AllowedDirectories: []string{outside}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws2.Close() }()
	if err := ws2.Upload(ctx, filepath.Join(outside, "hostfile.txt"), "copied.txt"); err != nil {
		t.Errorf("upload with allowed dir: %v", err)
	}
}

func TestLocalWorkspaceExecGuard(t *testing.T) {
	root := t.TempDir()
	ws, err := NewLocal(LocalOptions{
		Root: root,
		ExecGuard: func(_ context.Context, command string) error {
			if strings.Contains(command, "rm -rf") {
				return errors.New("denied by guard")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	if _, err := ws.Exec(context.Background(), "rm -rf /", ExecOptions{}); err == nil {
		t.Fatal("guard should reject rm -rf")
	}
	if _, err := ws.Exec(context.Background(), "echo ok", ExecOptions{}); err != nil {
		t.Fatalf("guard should allow echo: %v", err)
	}
}

func TestLocalWorkspaceProcessOutputConcurrent(t *testing.T) {
	root := t.TempDir()
	ws, err := NewLocalAt(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()

	h, err := ws.Start(context.Background(), "noisy", "for i in 1 2 3 4 5 6 7 8 9 10; do echo out-$i; echo err-$i >&2; done", ExecOptions{})
	if err != nil {
		t.Fatalf("start noisy: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		pi, err := ws.ProcessOutput(h.ID)
		if err != nil {
			t.Fatalf("process output: %v", err)
		}
		if !pi.Running {
			if !strings.Contains(pi.Stdout, "out-10") || !strings.Contains(pi.Stderr, "err-10") {
				t.Fatalf("unexpected output: stdout=%q stderr=%q exit=%d", pi.Stdout, pi.Stderr, pi.ExitCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("noisy process did not exit in time")
		}
	}
}
