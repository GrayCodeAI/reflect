// Package deliverables implements DeepSeek-Harness workspace-changes
// (per-turn private git tree snapshot diffs with file-tool fallback when
// git is absent) and structured deliverable tracking.
package deliverables

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultGitTimeout   = 3 * time.Second
	defaultMaxFiles     = 500
	defaultMaxFileBytes = 2 << 20
	maxDiffOutputBytes  = 8 << 20
)

// ChangeStatus describes a file change within one turn.
type ChangeStatus string

const (
	StatusAdded    ChangeStatus = "added"
	StatusModified ChangeStatus = "modified"
	StatusDeleted  ChangeStatus = "deleted"
)

// ChangedFile describes one changed path in a turn summary.
type ChangedFile struct {
	Path      string       `json:"path"`
	Status    ChangeStatus `json:"status"`
	Added     int          `json:"added"`
	Removed   int          `json:"removed"`
	Binary    bool         `json:"binary,omitempty"`
	Oversized bool         `json:"oversized,omitempty"`
}

// WorkspaceChangesSummary summarizes every path changed during a turn.
type WorkspaceChangesSummary struct {
	Turn       int           `json:"turn"`
	TotalFiles int           `json:"total_files"`
	Truncated  bool          `json:"truncated,omitempty"`
	Files      []ChangedFile `json:"files"`
}

// FileDiff holds before/after contents and unified diff text for one file.
type FileDiff struct {
	Path   string       `json:"path"`
	Status ChangeStatus `json:"status"`
	Patch  string       `json:"patch"`
	Binary bool         `json:"binary,omitempty"`
}

type fileCapture struct {
	existed bool
	binary  bool
	tooBig  bool
	content string
}

type turnRecord struct {
	summary WorkspaceChangesSummary
	diffs   map[string]FileDiff
}

type activeTurn struct {
	turn       int
	cwd        string
	repoRoot   string
	gitDir     string
	scratchDir string
	startTree  string
	captures   map[string]fileCapture
	touched    []string
}

// Tracker records per-turn workspace changes cleanly without touching git's
// working index or staging area.
type Tracker struct {
	mu           sync.RWMutex
	maxFiles     int
	maxFileBytes int64
	timeout      time.Duration
	active       *activeTurn
	turns        map[int]turnRecord
}

// NewTracker creates a new per-session workspace changes tracker.
func NewTracker() *Tracker {
	return &Tracker{
		maxFiles:     defaultMaxFiles,
		maxFileBytes: defaultMaxFileBytes,
		timeout:      defaultGitTimeout,
		turns:        make(map[int]turnRecord),
	}
}

// Close releases any temporary snapshot directory owned by an active turn.
func (t *Tracker) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active != nil && t.active.scratchDir != "" {
		_ = os.RemoveAll(t.active.scratchDir)
		t.active.scratchDir = ""
	}
	t.active = nil
}

// BeginTurn captures a non-invasive working-tree baseline at turn start.
func (t *Tracker) BeginTurn(ctx context.Context, turn int, workingDir string) {
	if t == nil || strings.TrimSpace(workingDir) == "" {
		return
	}
	t.mu.Lock()
	if t.active != nil && t.active.scratchDir != "" {
		_ = os.RemoveAll(t.active.scratchDir)
	}
	state := &activeTurn{
		turn:     turn,
		cwd:      workingDir,
		captures: make(map[string]fileCapture),
	}
	t.active = state
	t.mu.Unlock()

	root, gitDir, ok := detectGitRepo(ctx, workingDir, t.timeout)
	if !ok {
		return
	}
	scratch, err := os.MkdirTemp("", "reflect-ws-changes-*")
	if err != nil {
		return
	}
	tree, ok := snapshotWorkingTree(ctx, root, gitDir, scratch, filepath.Join(scratch, "start.idx"), t.timeout)
	if !ok {
		_ = os.RemoveAll(scratch)
		return
	}
	t.mu.Lock()
	if t.active == state {
		state.repoRoot = root
		state.gitDir = gitDir
		state.scratchDir = scratch
		state.startTree = tree
	} else {
		_ = os.RemoveAll(scratch)
	}
	t.mu.Unlock()
}

// BeforeMutate records the pre-mutation baseline of path if not already captured in this turn.
func (t *Tracker) BeforeMutate(path string) {
	if t == nil || path == "" {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active == nil {
		return
	}
	if _, seen := t.active.captures[abs]; seen {
		return
	}
	t.active.captures[abs] = captureDiskFile(abs, t.maxFileBytes)
	t.active.touched = append(t.active.touched, abs)
}

// AfterMutate marks path as touched so newly created/edited non-git files are included.
func (t *Tracker) AfterMutate(path string) {
	if t == nil || path == "" {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active == nil {
		return
	}
	for _, existing := range t.active.touched {
		if existing == abs {
			return
		}
	}
	t.active.touched = append(t.active.touched, abs)
}

// EndTurn computes the net delta between turn start and turn end.
func (t *Tracker) EndTurn(ctx context.Context, turn int) WorkspaceChangesSummary {
	if t == nil {
		return WorkspaceChangesSummary{Turn: turn}
	}
	t.mu.Lock()
	state := t.active
	if state != nil && state.turn != turn && turn == 0 {
		turn = state.turn
	}
	t.mu.Unlock()
	if state == nil {
		return WorkspaceChangesSummary{Turn: turn}
	}

	var rec turnRecord
	if state.startTree != "" && state.scratchDir != "" {
		rec = t.computeGitTurnChanges(ctx, state)
		_ = os.RemoveAll(state.scratchDir)
		t.mu.Lock()
		if t.active == state {
			state.scratchDir = ""
		}
		t.mu.Unlock()
	} else {
		rec = t.computeFallbackTurnChanges(state)
	}
	rec.summary.Turn = turn

	t.mu.Lock()
	t.turns[turn] = rec
	if t.active == state {
		t.active = nil
	}
	t.mu.Unlock()
	return rec.summary
}

// Summary returns the stored change summary for turn, if any.
func (t *Tracker) Summary(turn int) (WorkspaceChangesSummary, bool) {
	if t == nil {
		return WorkspaceChangesSummary{}, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	rec, ok := t.turns[turn]
	return rec.summary, ok
}

// Diff returns the on-demand file diff for one file within turn.
func (t *Tracker) Diff(turn int, filePath string) (FileDiff, bool) {
	if t == nil {
		return FileDiff{}, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	rec, ok := t.turns[turn]
	if !ok {
		return FileDiff{}, false
	}
	d, ok := rec.diffs[filepath.ToSlash(filePath)]
	return d, ok
}

func (t *Tracker) computeGitTurnChanges(ctx context.Context, state *activeTurn) turnRecord {
	endTree, ok := snapshotWorkingTree(ctx, state.repoRoot, state.gitDir, state.scratchDir, filepath.Join(state.scratchDir, "end.idx"), t.timeout)
	if !ok || endTree == state.startTree {
		return turnRecord{summary: WorkspaceChangesSummary{Turn: state.turn}, diffs: map[string]FileDiff{}}
	}

	env := snapshotGitEnv(state.gitDir, state.scratchDir, "")
	out, ok := runGitWithEnv(ctx, state.repoRoot, env, t.timeout, "diff-tree", "-r", "--numstat", state.startTree, endTree)
	if !ok {
		return turnRecord{summary: WorkspaceChangesSummary{Turn: state.turn}, diffs: map[string]FileDiff{}}
	}
	statusOut, _ := runGitWithEnv(ctx, state.repoRoot, env, t.timeout, "diff-tree", "-r", "--name-status", state.startTree, endTree)
	statusMap := parseNameStatus(statusOut)

	var all []ChangedFile
	diffs := make(map[string]FileDiff)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		path := filepath.ToSlash(strings.TrimSpace(fields[2]))
		st := statusMap[path]
		if st == "" {
			st = StatusModified
		}
		if fields[0] == "-" || fields[1] == "-" {
			all = append(all, ChangedFile{Path: path, Status: st, Binary: true})
			diffs[path] = FileDiff{Path: path, Status: st, Binary: true}
			continue
		}
		added, _ := strconv.Atoi(fields[0])
		removed, _ := strconv.Atoi(fields[1])
		all = append(all, ChangedFile{Path: path, Status: st, Added: added, Removed: removed})

		patchText, patchOK := runGitWithEnv(ctx, state.repoRoot, env, t.timeout, "diff-tree", "-p", state.startTree, endTree, "--", path)
		if patchOK {
			diffs[path] = FileDiff{Path: path, Status: st, Patch: patchText}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Path < all[j].Path })
	truncated := len(all) > t.maxFiles
	visible := all
	if truncated {
		visible = all[:t.maxFiles]
	}
	return turnRecord{
		summary: WorkspaceChangesSummary{
			Turn:       state.turn,
			TotalFiles: len(all),
			Truncated:  truncated,
			Files:      visible,
		},
		diffs: diffs,
	}
}

func (t *Tracker) computeFallbackTurnChanges(state *activeTurn) turnRecord {
	var files []ChangedFile
	diffs := make(map[string]FileDiff)
	seen := make(map[string]bool)
	for _, abs := range state.touched {
		if seen[abs] {
			continue
		}
		seen[abs] = true
		before := state.captures[abs]
		after := captureDiskFile(abs, t.maxFileBytes)
		rel, err := filepath.Rel(state.cwd, abs)
		if err != nil {
			rel = abs
		}
		rel = filepath.ToSlash(rel)

		var status ChangeStatus
		switch {
		case !before.existed && after.existed:
			status = StatusAdded
		case before.existed && !after.existed:
			status = StatusDeleted
		case before.existed && after.existed:
			if before.content == after.content && before.binary == after.binary && !before.tooBig && !after.tooBig {
				continue
			}
			status = StatusModified
		default:
			continue
		}

		if before.tooBig || after.tooBig {
			files = append(files, ChangedFile{Path: rel, Status: status, Oversized: true})
			diffs[rel] = FileDiff{Path: rel, Status: status}
			continue
		}
		if before.binary || after.binary {
			files = append(files, ChangedFile{Path: rel, Status: status, Binary: true})
			diffs[rel] = FileDiff{Path: rel, Status: status, Binary: true}
			continue
		}
		added, removed := approxLineCounts(before.content, after.content)
		files = append(files, ChangedFile{Path: rel, Status: status, Added: added, Removed: removed})
		diffs[rel] = FileDiff{
			Path:   rel,
			Status: status,
			Patch:  fmt.Sprintf("--- a/%s\n+++ b/%s\n-%d lines / +%d lines\n", rel, rel, removed, added),
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return turnRecord{
		summary: WorkspaceChangesSummary{Turn: state.turn, TotalFiles: len(files), Files: files},
		diffs:   diffs,
	}
}

func parseNameStatus(raw string) map[string]ChangeStatus {
	out := make(map[string]ChangeStatus)
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), "\t", 2)
		if len(fields) != 2 {
			continue
		}
		path := filepath.ToSlash(strings.TrimSpace(fields[1]))
		switch {
		case strings.HasPrefix(fields[0], "A"):
			out[path] = StatusAdded
		case strings.HasPrefix(fields[0], "D"):
			out[path] = StatusDeleted
		default:
			out[path] = StatusModified
		}
	}
	return out
}

func detectGitRepo(ctx context.Context, cwd string, timeout time.Duration) (root, gitDir string, ok bool) {
	if !hasGitAncestry(cwd) {
		return "", "", false
	}
	top, ok1 := runGitWithEnv(ctx, cwd, baseGitEnv(), timeout, "rev-parse", "--show-toplevel")
	if !ok1 {
		return "", "", false
	}
	top = strings.TrimSpace(top)
	gd, ok2 := runGitWithEnv(ctx, top, baseGitEnv(), timeout, "rev-parse", "--absolute-git-dir")
	if !ok2 {
		return "", "", false
	}
	return top, strings.TrimSpace(gd), true
}

func hasGitAncestry(dir string) bool {
	cur, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func snapshotWorkingTree(ctx context.Context, root, gitDir, scratchDir, indexFile string, timeout time.Duration) (string, bool) {
	realIndex := filepath.Join(gitDir, "index")
	if data, err := os.ReadFile(realIndex); err == nil {
		_ = os.WriteFile(indexFile, data, 0o600)
	}
	env := snapshotGitEnv(gitDir, scratchDir, indexFile)
	// Exclude scratchDir if nested under root.
	relScratch, err := filepath.Rel(root, scratchDir)
	addArgs := []string{"add", "-A", "--", "."}
	if err == nil && !strings.HasPrefix(relScratch, "..") && relScratch != "." {
		addArgs = append(addArgs, ":(exclude)"+filepath.ToSlash(relScratch))
	}
	if _, ok := runGitWithEnv(ctx, root, env, timeout, addArgs...); !ok {
		return "", false
	}
	tree, ok := runGitWithEnv(ctx, root, env, timeout, "write-tree")
	return strings.TrimSpace(tree), ok
}

func baseGitEnv() []string {
	return []string{
		"GIT_CONFIG_COUNT=0",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"LC_ALL=C",
	}
}

func snapshotGitEnv(gitDir, scratchDir, indexFile string) []string {
	objDir := filepath.Join(scratchDir, "objects")
	_ = os.MkdirAll(objDir, 0o700)
	env := append(
		baseGitEnv(),
		"GIT_DIR="+gitDir,
		"GIT_OBJECT_DIRECTORY="+objDir,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(gitDir, "objects"),
	)
	if indexFile != "" {
		env = append(env, "GIT_INDEX_FILE="+indexFile)
	}
	return env
}

func runGitWithEnv(ctx context.Context, cwd string, extraEnv []string, timeout time.Duration, args ...string) (string, bool) {
	rCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(rCtx, "git", args...) // #nosec G204 -- fixed git binary with structured subcommand args
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), extraEnv...)
	var out bytes.Buffer
	cmd.Stdout = ioLimitWriter(&out, maxDiffOutputBytes)
	if err := cmd.Run(); err != nil {
		return "", false
	}
	return out.String(), true
}

func ioLimitWriter(buf *bytes.Buffer, max int) io.Writer {
	return &limitedBufWriter{buf: buf, max: max}
}

type limitedBufWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *limitedBufWriter) Write(p []byte) (int, error) {
	if w.buf.Len() < w.max {
		take := min(len(p), w.max-w.buf.Len())
		w.buf.Write(p[:take])
	}
	return len(p), nil
}

func captureDiskFile(path string, maxBytes int64) fileCapture {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return fileCapture{existed: false}
	}
	if info.Size() > maxBytes {
		return fileCapture{existed: true, tooBig: true}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fileCapture{existed: true, tooBig: true}
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return fileCapture{existed: true, binary: true}
	}
	return fileCapture{existed: true, content: string(raw)}
}

func approxLineCounts(before, after string) (added, removed int) {
	if before == "" && after == "" {
		return 0, 0
	}
	bLines := strings.Split(strings.TrimSuffix(before, "\n"), "\n")
	if before == "" {
		bLines = nil
	}
	aLines := strings.Split(strings.TrimSuffix(after, "\n"), "\n")
	if after == "" {
		aLines = nil
	}
	counts := make(map[string]int, len(bLines))
	for _, l := range bLines {
		counts[l]++
	}
	for _, l := range aLines {
		if counts[l] > 0 {
			counts[l]--
		} else {
			added++
		}
	}
	for _, rem := range counts {
		removed += rem
	}
	return added, removed
}
