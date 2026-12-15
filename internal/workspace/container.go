package workspace

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/sandbox"
)

// ContainerWorkspace executes commands inside a zero-trust isolated container
// or microVM sandbox (Docker, Microsandbox, or OS sandbox) bound strictly to a
// single confined workspace/worktree root while delegating path-confined file
// operations to an embedded LocalWorkspace.
type ContainerWorkspace struct {
	local  *LocalWorkspace
	cfg    sandbox.Config
	runner func(ctx context.Context, cfg sandbox.Config, workdir, command string) (string, error)
}

var _ Workspace = (*ContainerWorkspace)(nil)

// NewContainerWorkspace creates a Workspace backed by sandbox.Config (defaults
// to ModeDocker + PresetWorkspaceWrite when Mode is unset) confined to root.
func NewContainerWorkspace(root string, cfg sandbox.Config) (*ContainerWorkspace, error) {
	local, err := NewLocalAt(root)
	if err != nil {
		return nil, err
	}
	if cfg.Mode == "" {
		cfg.Mode = sandbox.ModeDocker
	}
	if cfg.Preset == "" {
		cfg.Preset = sandbox.PresetWorkspaceWrite
	}
	resolved, err := sandbox.ResolveConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &ContainerWorkspace{
		local:  local,
		cfg:    resolved,
		runner: sandbox.Run,
	}, nil
}

// Root returns the canonical workspace root path.
func (c *ContainerWorkspace) Root() string { return c.local.Root() }

// SandboxConfig returns the resolved sandbox configuration enforced on Exec.
func (c *ContainerWorkspace) SandboxConfig() sandbox.Config { return c.cfg }

// Exec runs command inside the configured isolated sandbox rooted at the
// confined workspace directory.
func (c *ContainerWorkspace) Exec(ctx context.Context, command string, opts ExecOptions) (ExecResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	workDir := c.local.Root()
	if strings.TrimSpace(opts.Dir) != "" {
		resolved, err := c.local.resolveWithin(opts.Dir)
		if err != nil {
			return ExecResult{}, err
		}
		workDir = resolved
	}
	execCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	wrappedCmd := command
	if len(opts.Env) > 0 {
		var exports strings.Builder
		for k, v := range opts.Env {
			if isValidEnvKey(k) {
				fmt.Fprintf(&exports, "export %s=%s; ", k, shellQuote(v))
			}
		}
		wrappedCmd = exports.String() + command
	}

	out, runErr := c.runner(execCtx, c.cfg, workDir, wrappedCmd)
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return ExecResult{}, fmt.Errorf("container workspace exec: %w", runErr)
		}
	}
	return ExecResult{
		ExitCode: exitCode,
		Stdout:   out,
	}, nil
}

// Upload copies a confined host file into the workspace.
func (c *ContainerWorkspace) Upload(ctx context.Context, localPath, remotePath string) error {
	return c.local.Upload(ctx, localPath, remotePath)
}

// Download copies a workspace file to a confined host path.
func (c *ContainerWorkspace) Download(ctx context.Context, remotePath, localPath string) error {
	return c.local.Download(ctx, remotePath, localPath)
}

// Start launches a background process scoped to the workspace.
func (c *ContainerWorkspace) Start(ctx context.Context, name, command string, opts ExecOptions) (ProcessHandle, error) {
	return c.local.Start(ctx, name, command, opts)
}

// Stop stops a background process started via Start.
func (c *ContainerWorkspace) Stop(ctx context.Context, id string) error {
	return c.local.Stop(ctx, id)
}

// List lists entries under a workspace-relative directory.
func (c *ContainerWorkspace) List(ctx context.Context, rel string) ([]Entry, error) {
	return c.local.List(ctx, rel)
}

// Stat stats a workspace-relative path.
func (c *ContainerWorkspace) Stat(ctx context.Context, rel string) (FileInfo, error) {
	return c.local.Stat(ctx, rel)
}

// Close releases background processes owned by the workspace.
func (c *ContainerWorkspace) Close() error {
	return c.local.Close()
}

func isValidEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if i == 0 && r >= '0' && r <= '9' {
			return false
		}
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func (w *LocalWorkspace) resolveWithin(rel string) (string, error) {
	target := rel
	if !filepath.IsAbs(target) {
		target = filepath.Join(w.Root(), rel)
	}
	canon, err := guardedAbs(target)
	if err != nil {
		return "", err
	}
	if !sameOrWithin(canon, w.Root()) {
		return "", fmt.Errorf("%w: %s", ErrPathEscape, rel)
	}
	return canon, nil
}
