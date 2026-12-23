package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

const (
	// maxCaptureBytes caps captured stdout/stderr per Exec/Start process
	// (the Bash background-task capture cap is 200_000; foreground gets more).
	maxCaptureBytes    = 1 << 20
	maxLocalProcesses  = 50 // mirrors the Bash tool background-task cap
	defaultExecTimeout = 0  // 0 = ctx governs
)

// LocalOptions configures a LocalWorkspace.
type LocalOptions struct {
	Root string
	// AllowedDirectories grants extra host roots for the LOCAL side of
	// Upload/Download (mirrors the file tools' allowed directories). The
	// workspace side is always confined to Root alone.
	AllowedDirectories []string
	// ExecGuard, when set, must approve every Exec/Start command. This is
	// where a caller routes the permission engine; nil means the caller is
	// already-trusted internal code (fan-out/mission/setup paths), never
	// raw model input.
	ExecGuard func(ctx context.Context, command string) error
}

type LocalWorkspace struct {
	root    string // canonical
	allowed []string
	guard   func(ctx context.Context, command string) error
	nextID  atomic.Int64
	mu      sync.Mutex
	procs   map[string]*runningProcess
}

type runningProcess struct {
	id      string
	name    string
	command string
	cmd     *exec.Cmd
	done    chan struct{}
	mu      sync.Mutex
	out     *cappedBuffer
	errBuf  *cappedBuffer
	exit    int
	stopped bool
}

// cappedBuffer discards beyond cap and records truncation.
// It is safe for concurrent writes (from os/exec copy goroutines) and reads
// (from ProcessOutput snapshots).
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len() >= maxCaptureBytes {
		c.truncated = true
		return len(p), nil
	}
	if room := maxCaptureBytes - c.buf.Len(); len(p) > room {
		c.buf.Write(p[:room])
		c.truncated = true
	} else {
		c.buf.Write(p)
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *cappedBuffer) Truncated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.truncated
}

// NewLocalAt builds a LocalWorkspace rooted at root (must be an existing dir).
func NewLocalAt(root string) (*LocalWorkspace, error) {
	return NewLocal(LocalOptions{Root: root})
}

// NewLocal builds a LocalWorkspace. Root is canonicalised (Abs +
// EvalSymlinks) once; every later path is checked against that canonical
// root, so symlink swaps inside the tree cannot silently retarget ops.
func NewLocal(opts LocalOptions) (*LocalWorkspace, error) {
	if strings.TrimSpace(opts.Root) == "" {
		return nil, fmt.Errorf("workspace: root is required")
	}
	abs, err := filepath.Abs(opts.Root)
	if err != nil {
		return nil, err
	}
	canon, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("workspace: root %s: %w", opts.Root, err)
	}
	info, err := os.Stat(canon)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace: root %s is not a directory", canon)
	}
	ws := &LocalWorkspace{root: canon, guard: opts.ExecGuard, procs: make(map[string]*runningProcess)}
	for _, d := range opts.AllowedDirectories {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		c, err := guardedAbs(d)
		if err != nil {
			return nil, err
		}
		ws.allowed = append(ws.allowed, c)
	}
	return ws, nil
}

func (w *LocalWorkspace) Root() string { return w.root }

// guardedAbs mirrors internal/tool/path_guard.go namesakes: resolve
// symlinks on the longest existing prefix and re-append the non-existent
// tail, so not-yet-created destinations are still confinement-checked
// against their canonical parent.
func guardedAbs(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	var tail []string
	cur := abs
	for {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		cur = parent
	}
	resolved, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return abs, nil
	}
	if len(tail) > 0 {
		resolved = filepath.Join(append([]string{resolved}, tail...)...)
	}
	return resolved, nil
}

func sameOrWithin(path, root string) bool {
	path = filepath.Clean(path)
	root = filepath.Clean(root)
	if path == root {
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// resolveRemote maps a workspace-relative (or absolute-inside-root) path to
// its canonical absolute form, rejecting any escape (../, symlink).
func (w *LocalWorkspace) resolveRemote(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	candidate := rel
	if candidate == "" {
		candidate = "."
	}
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(w.root, candidate)
	}
	canon, err := guardedAbs(candidate)
	if err != nil {
		return "", err
	}
	if !sameOrWithin(canon, w.root) {
		return "", fmt.Errorf("%w: %q resolves outside %s", ErrPathEscape, rel, w.root)
	}
	return canon, nil
}

// resolveLocal maps a host-side path for Upload/Download to its canonical
// form, confined to the workspace root plus AllowedDirectories.
func (w *LocalWorkspace) resolveLocal(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("workspace: local path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	canon, err := guardedAbs(abs)
	if err != nil {
		return "", err
	}
	for _, root := range append([]string{w.root}, w.allowed...) {
		if sameOrWithin(canon, root) {
			return canon, nil
		}
	}
	return "", fmt.Errorf("%w: local path %q is outside the workspace and allowed directories", ErrPathEscape, path)
}

func (w *LocalWorkspace) checkGuard(ctx context.Context, command string) error {
	if w.guard == nil {
		return nil
	}
	return w.guard(ctx, command)
}

func mergedEnv(extra map[string]string) []string {
	base := env.SubprocessEnv()
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]bool, len(base))
	for i, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if v, ok := extra[k]; ok {
			base[i] = k + "=" + v
			seen[k] = true
		}
	}
	for k, v := range extra {
		if !seen[k] {
			base = append(base, k+"="+v)
		}
	}
	return base
}

func shellCommand(ctx context.Context, dir, command string, opts ExecOptions, stdin io.Reader) (*exec.Cmd, *cappedBuffer, *cappedBuffer, error) {
	cmd := exec.CommandContext(ctx, "bash", "-o", "pipefail", "-c", command) // #nosec G204 -- caller-trusted command string; guard hook is the policy seam
	cmd.Dir = dir
	cmd.Env = mergedEnv(opts.Env)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	outBuf := &cappedBuffer{}
	errBuf := &cappedBuffer{}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf
	return cmd, outBuf, errBuf, nil
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// Exec runs command synchronously in the workspace (or a confined subdir).
func (w *LocalWorkspace) Exec(ctx context.Context, command string, opts ExecOptions) (ExecResult, error) {
	if err := w.checkGuard(ctx, command); err != nil {
		return ExecResult{ExitCode: -1}, err
	}
	dir, err := w.resolveRemote(opts.Dir)
	if err != nil {
		return ExecResult{ExitCode: -1}, err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ExecResult{ExitCode: -1}, fmt.Errorf("workspace: exec dir %q: %w", opts.Dir, err)
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultExecTimeout
	}
	runCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd, outBuf, errBuf, _ := shellCommand(runCtx, dir, command, opts, opts.Stdin)
	runErr := procgroup.Run(cmd)
	res := ExecResult{
		ExitCode:  exitCodeOf(runErr),
		Stdout:    outBuf.String(),
		Stderr:    errBuf.String(),
		Truncated: outBuf.Truncated() || errBuf.Truncated(),
	}
	if runErr != nil && res.ExitCode == -1 {
		// Start/ctx failure (not a plain non-zero exit) surfaces as error
		// only when the process never really ran the command; cancellation
		// still returns the partial output plus ctx.Err for the caller.
		if cerr := runCtx.Err(); cerr != nil {
			return res, cerr
		}
		// e.g. bash missing: exit -1 with no ExitError. Treat as start error
		// only if there is no output at all; otherwise keep exit semantics.
		if res.Stdout == "" && res.Stderr == "" {
			return res, runErr
		}
	}
	return res, nil
}

// Start launches command in the background (see Workspace.Start).
func (w *LocalWorkspace) Start(ctx context.Context, name, command string, opts ExecOptions) (ProcessHandle, error) {
	if err := w.checkGuard(ctx, command); err != nil {
		return ProcessHandle{}, err
	}
	dir, err := w.resolveRemote(opts.Dir)
	if err != nil {
		return ProcessHandle{}, err
	}
	w.mu.Lock()
	active := 0
	for _, p := range w.procs {
		select {
		case <-p.done:
		default:
			active++
		}
	}
	if active >= maxLocalProcesses {
		w.mu.Unlock()
		return ProcessHandle{}, fmt.Errorf("workspace: max local processes (%d) reached — stop one first", maxLocalProcesses)
	}
	w.mu.Unlock()

	if strings.TrimSpace(name) == "" {
		name = "proc"
	}
	id := fmt.Sprintf("%s-%d", name, w.nextID.Add(1))
	// Background processes outlive the request ctx, mirroring the Bash
	// tool's startBackgroundBash: Stop/Close own their lifetime.
	cmd, outBuf, errBuf, _ := shellCommand(context.Background(), dir, command, opts, nil)
	p := &runningProcess{id: id, name: name, command: command, cmd: cmd, done: make(chan struct{}), out: outBuf, errBuf: errBuf, exit: -1}
	w.mu.Lock()
	w.procs[id] = p
	w.mu.Unlock()
	if err := procgroup.Start(cmd); err != nil {
		w.mu.Lock()
		delete(w.procs, id)
		w.mu.Unlock()
		return ProcessHandle{}, err
	}
	go func() {
		waitErr := cmd.Wait()
		p.mu.Lock()
		p.exit = exitCodeOf(waitErr)
		p.mu.Unlock()
		close(p.done)
	}()
	return ProcessHandle{ID: id, Name: name}, nil
}

// ProcessInfo is a LocalWorkspace-only snapshot (not part of the Workspace
// interface) so callers/tests can observe Start processes.
type ProcessInfo struct {
	ID       string
	Name     string
	Command  string
	Running  bool
	ExitCode int
	Stdout   string
	Stderr   string
}

// ProcessOutput returns a ProcessInfo snapshot for a started process.
func (w *LocalWorkspace) ProcessOutput(id string) (ProcessInfo, error) {
	w.mu.Lock()
	p, ok := w.procs[id]
	w.mu.Unlock()
	if !ok {
		return ProcessInfo{}, fmt.Errorf("workspace: unknown process %q", id)
	}
	running := true
	select {
	case <-p.done:
		running = false
	default:
	}
	p.mu.Lock()
	exit := p.exit
	p.mu.Unlock()
	return ProcessInfo{
		ID: p.id, Name: p.name, Command: p.command, Running: running, ExitCode: exit,
		Stdout: p.out.String(), Stderr: p.errBuf.String(),
	}, nil
}

// Stop kills a started process tree (idempotent for finished processes).
func (w *LocalWorkspace) Stop(_ context.Context, id string) error {
	w.mu.Lock()
	p, ok := w.procs[id]
	w.mu.Unlock()
	if !ok {
		return fmt.Errorf("workspace: unknown process %q", id)
	}
	select {
	case <-p.done:
		return nil
	default:
	}
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	if p.cmd.Process == nil {
		return nil
	}
	return procgroup.Kill(p.cmd.Process)
}

// Close stops every still-running process.
func (w *LocalWorkspace) Close() error {
	w.mu.Lock()
	ids := make([]string, 0, len(w.procs))
	for id := range w.procs {
		ids = append(ids, id)
	}
	w.mu.Unlock()
	for _, id := range ids {
		_ = w.Stop(context.Background(), id)
	}
	return nil
}

// Upload copies a confined local file into the workspace.
func (w *LocalWorkspace) Upload(ctx context.Context, localPath, remotePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	src, err := w.resolveLocal(localPath)
	if err != nil {
		return err
	}
	dst, err := w.resolveRemote(remotePath)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("workspace: upload source %q is not a regular file", localPath)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src) // #nosec G204 -- src confinement-checked above
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return w.writeRemote(dst, in, info.Mode().Perm())
}

// Download copies a workspace file to a confined local path.
func (w *LocalWorkspace) Download(ctx context.Context, remotePath, localPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	src, err := w.resolveRemote(remotePath)
	if err != nil {
		return err
	}
	dst, err := w.resolveLocal(localPath)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("workspace: download source %q is not a regular file", remotePath)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src) // #nosec G204 -- src confinement-checked above
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return writeLocal(dst, in, info.Mode().Perm())
}

// writeRemote writes via a root pinned to the destination's canonical
// parent (os.Root), closing the symlink-swap race after the confinement
// check — the same discipline as internal/tool's guardedRootPath.
func (w *LocalWorkspace) writeRemote(dst string, in io.Reader, perm os.FileMode) error {
	root, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	return root.WriteFile(filepath.Base(dst), data, perm)
}

func writeLocal(dst string, in io.Reader, perm os.FileMode) error {
	root, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	return root.WriteFile(filepath.Base(dst), data, perm)
}

// List returns the sorted entries of a confined directory.
func (w *LocalWorkspace) List(_ context.Context, rel string) ([]Entry, error) {
	dir, err := w.resolveRemote(rel)
	if err != nil {
		return nil, err
	}
	infos, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(infos))
	for _, de := range infos {
		info, err := de.Info()
		if err != nil {
			continue // broken symlink etc.: surface the rest, don't fail the listing
		}
		out = append(out, Entry{Name: de.Name(), Size: info.Size(), IsDir: de.IsDir(), ModTime: info.ModTime()})
	}
	return out, nil
}

// Stat stats a confined path.
func (w *LocalWorkspace) Stat(_ context.Context, rel string) (FileInfo, error) {
	p, err := w.resolveRemote(rel)
	if err != nil {
		return FileInfo{}, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return FileInfo{}, err
	}
	return FileInfo{
		Name: info.Name(), Size: info.Size(), IsDir: info.IsDir(),
		ModTime: info.ModTime(), Mode: info.Mode().String(),
	}, nil
}
