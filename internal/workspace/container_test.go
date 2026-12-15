package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
)

func TestContainerWorkspaceExecConfinementAndConfig(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o750); err != nil {
		t.Fatal(err)
	}

	cw, err := NewContainerWorkspace(root, sandbox.Config{
		Mode:   sandbox.ModeDocker,
		Preset: sandbox.PresetWorkspaceWrite,
	})
	if err != nil {
		t.Fatalf("NewContainerWorkspace: %v", err)
	}
	defer func() { _ = cw.Close() }()

	if cw.SandboxConfig().Mode != sandbox.ModeDocker || cw.SandboxConfig().Preset != sandbox.PresetWorkspaceWrite {
		t.Fatalf("unexpected sandbox config: %+v", cw.SandboxConfig())
	}

	var capturedDir, capturedCmd string
	cw.runner = func(_ context.Context, _ sandbox.Config, workdir, command string) (string, error) {
		capturedDir = workdir
		capturedCmd = command
		return "isolated-ok", nil
	}

	res, err := cw.Exec(context.Background(), "echo hi", ExecOptions{
		Dir: "sub",
		Env: map[string]string{"FOO": "bar"},
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode != 0 || res.Stdout != "isolated-ok" {
		t.Fatalf("unexpected ExecResult: %+v", res)
	}
	if !strings.HasSuffix(capturedDir, "sub") || !strings.Contains(capturedCmd, "export FOO='bar'") {
		t.Fatalf("unexpected runner args: dir=%q cmd=%q", capturedDir, capturedCmd)
	}

	if _, err := cw.Exec(context.Background(), "pwd", ExecOptions{Dir: "../../etc"}); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape on traversal, got %v", err)
	}
}
