package snapshot

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/filelock"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Tracker maintains a shadow git repository that records every file change
// the agent makes. Supports point-in-time restore and selective revert.
type Tracker struct {
	projectDir string
	shadowDir  string
	mu         sync.Mutex
}

// Patch is a recorded snapshot.
type Patch struct {
	Hash      string    `json:"hash"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
}

// FileDiff is how a file has changed since a snapshot.
type FileDiff struct {
	File      string `json:"file"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Status    string `json:"status"` // added, deleted, modified
}

// New creates a Tracker for the given project directory.
// Each project has its own Git history under Reflect's state directory.
func New(projectDir string) *Tracker {
	if abs, err := filepath.Abs(projectDir); err == nil {
		projectDir = abs
	}
	return &Tracker{
		projectDir: projectDir,
		shadowDir:  filepath.Join(storage.ProjectStateDir(projectDir), "snapshots"),
	}
}

// Init initializes the shadow git repository if it doesn't exist.
func (t *Tracker) Init() error { return t.InitCtx(context.Background()) }

func (t *Tracker) InitCtx(ctx context.Context) error {
	unlock, err := t.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	// Check if already initialized
	if _, err := os.Stat(filepath.Join(t.shadowDir, ".git")); err == nil {
		return nil
	}

	// Initialize as a regular repo with the project as work tree
	if err := t.gitWorkCtx(ctx, "init"); err != nil {
		return err
	}
	if err := t.gitWorkCtx(ctx, "config", "user.email", "reflect@snapshot"); err != nil {
		return fmt.Errorf("config email: %w", err)
	}
	if err := t.gitWorkCtx(ctx, "config", "user.name", "reflect-snapshot"); err != nil {
		return fmt.Errorf("config name: %w", err)
	}
	if err := t.gitWorkCtx(ctx, "config", "commit.gpgsign", "false"); err != nil {
		return fmt.Errorf("config commit signing: %w", err)
	}
	if err := t.gitWorkCtx(ctx, "config", "tag.gpgsign", "false"); err != nil {
		return fmt.Errorf("config tag signing: %w", err)
	}
	return nil
}

// Track takes a snapshot of the current project state. Returns the commit hash.
func (t *Tracker) Track(message string) (string, error) {
	return t.TrackCtx(context.Background(), message)
}

// TrackCtx is like Track but respects ctx, allowing callers to bound slow
// git operations (e.g., a hung filesystem) and avoid goroutine leaks.
func (t *Tracker) TrackCtx(ctx context.Context, message string) (string, error) {
	unlock, err := t.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	return t.track(ctx, message)
}

func (t *Tracker) track(ctx context.Context, message string) (string, error) {
	if message == "" {
		message = "snapshot " + time.Now().Format("15:04:05")
	}

	// Add all files from project dir
	if err := t.gitWorkCtx(ctx, "add", "--all", "--", t.projectDir); err != nil {
		return "", fmt.Errorf("add: %w", err)
	}

	err := t.gitWorkCtx(ctx, "diff", "--cached", "--quiet")
	if err == nil {
		var head string
		head, err = t.gitWorkOutputCtx(ctx, "rev-parse", "--verify", "--quiet", "--short", "HEAD")
		if err == nil {
			return strings.TrimSpace(head), nil
		}
	}
	// diff exits 1 for staged changes. rev-parse --verify --quiet exits 1
	// for a new repository, which still needs a commit for an empty project.
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return "", fmt.Errorf("check snapshot state: %w", err)
	}

	// Commit
	if err := t.gitWorkCtx(ctx, "commit", "-m", message, "--allow-empty"); err != nil {
		return "", fmt.Errorf("commit: %w", err)
	}

	out, err := t.gitWorkOutputCtx(ctx, "rev-parse", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// Restore resets the project directory to the state at the given snapshot. What
// the files are now, with all edits made since the last snapshot, becomes the
// newest snapshot first, so nothing is lost.
func (t *Tracker) Restore(hash string) error {
	_, err := t.RestoreCtx(context.Background(), hash)
	return err
}

// RestoreCtx returns the exact recovery point made under the lock. Another
// window may have added newer snapshots by the time the host renders it.
func (t *Tracker) RestoreCtx(ctx context.Context, hash string) (string, error) {
	unlock, err := t.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	if err := t.checkHash(ctx, hash); err != nil {
		return "", err
	}
	backup, err := t.track(ctx, "before restoring "+hash)
	if err != nil {
		return "", fmt.Errorf("save the current files: %w", err)
	}
	if err := t.gitWorkCtx(ctx, "checkout", "--no-overlay", hash, "--", t.projectDir); err != nil {
		return backup, fmt.Errorf("checkout interrupted or failed, previous files are in %s: %w", backup, err)
	}
	return backup, nil
}

func (t *Tracker) checkHash(ctx context.Context, hash string) error {
	if len(hash) < 4 || len(hash) > 64 || strings.Trim(hash, "abcdefABCDEF0123456789") != "" {
		return fmt.Errorf("invalid snapshot ID %q", hash)
	}
	if _, err := t.gitWorkOutputCtx(ctx, "rev-parse", "--verify", "--quiet", hash+"^{commit}"); err != nil {
		return fmt.Errorf("unknown or ambiguous snapshot %q: %w", hash, err)
	}
	return nil
}

// Changes returns how the project's files differ now from the given snapshot.
func (t *Tracker) Changes(hash string) ([]FileDiff, error) {
	return t.ChangesCtx(context.Background(), hash)
}

func (t *Tracker) ChangesCtx(ctx context.Context, hash string) ([]FileDiff, error) {
	unlock, err := t.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()

	if err := t.checkHash(ctx, hash); err != nil {
		return nil, err
	}
	// New files only count once they are in the shadow repository's index.
	if err := t.gitWorkCtx(ctx, "add", "--all", "--", t.projectDir); err != nil {
		return nil, fmt.Errorf("add: %w", err)
	}
	// Each file is there twice: as ":modes hashes status NUL name NUL", then as
	// "added TAB deleted TAB name NUL", with "-" for the lines of a binary file.
	out, err := t.gitWorkOutputCtx(ctx, "diff", "--cached", "--no-renames", "--raw", "--numstat", "-z", hash, "--")
	if err != nil {
		return nil, fmt.Errorf("compare with snapshot %s: %w", hash, gitError(err))
	}
	names := map[string]string{"A": "added", "D": "deleted"}
	status := map[string]string{}
	var diffs []FileDiff
	for fields := strings.Split(out, "\x00"); len(fields) > 1; fields = fields[1:] {
		if strings.HasPrefix(fields[0], ":") {
			status[fields[1]] = names[fields[0][len(fields[0])-1:]]
			fields = fields[1:]
			continue
		}
		added, rest, _ := strings.Cut(fields[0], "\t")
		deleted, file, _ := strings.Cut(rest, "\t")
		d := FileDiff{File: file, Status: cmp.Or(status[file], "modified")}
		d.Additions, _ = strconv.Atoi(added)
		d.Deletions, _ = strconv.Atoi(deleted)
		diffs = append(diffs, d)
	}
	return diffs, nil
}

// gitError adds what git printed to the exit status it ended with.
func gitError(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	return err
}

// History returns the last N snapshots.
func (t *Tracker) History(limit int) ([]Patch, error) {
	return t.HistoryCtx(context.Background(), limit)
}

func (t *Tracker) HistoryCtx(ctx context.Context, limit int) ([]Patch, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if limit <= 0 {
		limit = 20
	}

	out, err := t.gitWorkOutputCtx(ctx, "log", "--format=%h|%s|%ai", fmt.Sprintf("-%d", limit))
	if err != nil {
		return nil, nil // no commits yet
	}

	var patches []Patch
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) < 3 {
			continue
		}
		ts, _ := time.Parse("2006-01-02 15:04:05 -0700", parts[2])
		patches = append(patches, Patch{
			Hash:      parts[0],
			Message:   parts[1],
			Timestamp: ts,
		})
	}
	return patches, nil
}

// Cleanup runs garbage collection on the shadow repo.
func (t *Tracker) Cleanup(maxAge time.Duration) error {
	unlock, err := t.lock(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	cutoff := time.Now().Add(-maxAge).Format(time.RFC3339)
	if err := t.gitWork("reflog", "expire", "--expire="+cutoff, "--all"); err != nil {
		return fmt.Errorf("reflog expire: %w", err)
	}
	if err := t.gitWork("gc", "--prune="+cutoff); err != nil {
		return fmt.Errorf("gc: %w", err)
	}
	return nil
}

func (t *Tracker) gitWork(args ...string) error {
	return t.gitWorkCtx(context.Background(), args...)
}

func (t *Tracker) gitWorkCtx(ctx context.Context, args ...string) error {
	args = append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git executable
	cmd.Dir = t.shadowDir
	cmd.Env = append(
		os.Environ(),
		"GIT_WORK_TREE="+t.projectDir,
		"GIT_DIR="+filepath.Join(t.shadowDir, ".git"),
		"GIT_INDEX_FILE="+filepath.Join(t.shadowDir, ".git", "index"),
	)
	out, err := procgroup.CombinedOutput(cmd)
	if err != nil {
		return fmt.Errorf("%s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func (t *Tracker) gitWorkOutputCtx(ctx context.Context, args ...string) (string, error) {
	args = append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)
	cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git executable
	cmd.Dir = t.shadowDir
	cmd.Env = append(
		os.Environ(),
		"GIT_WORK_TREE="+t.projectDir,
		"GIT_DIR="+filepath.Join(t.shadowDir, ".git"),
		"GIT_INDEX_FILE="+filepath.Join(t.shadowDir, ".git", "index"),
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := procgroup.Run(cmd)
	return out.String(), err
}

// lock keeps other goroutines and other Reflect processes from changing the
// shadow repository until the returned function is called.
func (t *Tracker) lock(ctx context.Context) (func(), error) {
	t.mu.Lock()
	unlock, locked, err := filelock.TryLockContext(ctx, filepath.Join(t.shadowDir, "lock"), 0)
	if err == nil && !locked {
		err = ctx.Err()
	}
	if err != nil {
		t.mu.Unlock()
		return nil, err
	}
	// No git process is running, so this one was left by one that was killed.
	// Without this, every later snapshot fails with
	// "Unable to create .../index.lock: File exists".
	_ = os.Remove(filepath.Join(t.shadowDir, ".git", "index.lock"))
	return func() {
		unlock()
		t.mu.Unlock()
	}, nil
}
