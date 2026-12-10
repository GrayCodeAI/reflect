// Package workspace defines the Workspace seam (P1-6 / G07): one interface
// for executing commands and moving files in an agent's working tree.
//
// v1 ships exactly one implementation, LocalWorkspace (host filesystem,
// behind path-confinement guards). Docker/SSH/E2B implementations are
// explicitly deferred (env-gated later); the existing shell.sandbox /
// shell.e2b harness-profile providers remain BashTool backends untouched.
// A future remote implementation must honour the same contract: every
// workspace-relative path is confined to the workspace root (no `../`
// escape, no symlink escape) and Exec runs with an explicit working dir.
package workspace

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrPathEscape is returned when a path would resolve outside the allowed
// roots (workspace root plus any caller-granted AllowedDirectories).
var ErrPathEscape = errors.New("workspace: path escapes workspace root")

// ErrHumanRequired is returned by fan-out apply when no safe
// fast-forward/cherry-pick exists. Reflect never auto-merges: a human must
// resolve the conflict themselves.
var ErrHumanRequired = errors.New("workspace: human decision required (no auto-merge)")

// ExecOptions controls a single Exec/Start call.
type ExecOptions struct {
	// Dir is a workspace-relative directory ("" = workspace root).
	Dir string
	// Env holds extra/override environment variables.
	Env map[string]string
	// Stdin is fed to the command's stdin (Exec only).
	Stdin io.Reader
	// Timeout bounds foreground Exec. Zero means ctx governs.
	Timeout time.Duration
}

// ExecResult is the outcome of a foreground Exec. A non-zero ExitCode is
// NOT an error: it is data the caller classifies (e.g. verify pass/fail).
// Error is reserved for guard/confinement/start failures.
type ExecResult struct {
	ExitCode  int
	Stdout    string
	Stderr    string
	Truncated bool // stdout or stderr hit the capture cap
}

// ProcessHandle identifies a long-running Start process.
type ProcessHandle struct {
	ID   string
	Name string
}

// Entry is one List result.
type Entry struct {
	Name    string
	Size    int64
	IsDir   bool
	ModTime time.Time
}

// FileInfo is one Stat result.
type FileInfo struct {
	Name    string
	Size    int64
	IsDir   bool
	ModTime time.Time
	Mode    string
}

// Workspace is the execution/file seam. Implementations must confine all
// workspace-relative paths to their root.
type Workspace interface {
	// Root returns the canonical (symlink-resolved) workspace root.
	Root() string
	// Exec runs command (shell string) to completion.
	Exec(ctx context.Context, command string, opts ExecOptions) (ExecResult, error)
	// Upload copies a local host file into the workspace at remotePath
	// (workspace-relative or absolute-inside-root). Local side is likewise
	// confined to the root / AllowedDirectories.
	Upload(ctx context.Context, localPath, remotePath string) error
	// Download copies remotePath (workspace-relative) to a local host path,
	// confined the same way as Upload's local side.
	Download(ctx context.Context, remotePath, localPath string) error
	// Start launches a long-running command and returns immediately.
	// The process outlives ctx (mirrors the Bash tool's background tasks)
	// and is stopped with Stop or Close.
	Start(ctx context.Context, name, command string, opts ExecOptions) (ProcessHandle, error)
	// Stop kills the whole process tree of a started process.
	Stop(ctx context.Context, id string) error
	// List returns the entries of a workspace-relative directory.
	List(ctx context.Context, rel string) ([]Entry, error)
	// Stat stats a workspace-relative path.
	Stat(ctx context.Context, rel string) (FileInfo, error)
	// Close stops all running processes.
	Close() error
}

var _ Workspace = (*LocalWorkspace)(nil)
