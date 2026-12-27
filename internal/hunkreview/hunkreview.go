// Package hunkreview implements P1-4 of docs/plans/top20-p1-hunk-review-ship.md:
// per-turn agent-hunk attribution, shadow snapshots, hunk reject, and the
// dirty-first Ship flow. It shells out to git only (via internal/gitcmd, the
// existing hardened precedent) and is pure Go (zero CGO).
//
// Attribution model: the tracker captures, per turn, the pre-agent content
// (baseline) of every file the agent touches — via the tool-layer
// BeforeFileMutate hook for
// Write/Edit/StructuredEdit/Patch/SmartCreate, or the HEAD version for
// other mutating tools captured post-hoc. Agent hunks are the diff from
// that baseline to the current working-tree file, so edits the user made
// before the agent touched the file are excluded from the agent patch set
// and are preserved when an agent hunk is rejected.
package hunkreview

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/gitcmd"
	"github.com/GrayCodeAI/reflect/internal/safewrite"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// BlindSpotNotice is the UX copy that must accompany shadow checkpoints:
// state honestly what a file-copy shadow cannot see.
const BlindSpotNotice = "Shadow checkpoints cover tracked working-tree files only — shell side effects are irreversible and symlinks are skipped."

// Size guards for shadow storage. Files over MaxFileBytes, or snapshots that
// would exceed MaxTotalBytes in a turn, are skipped and recorded in the
// manifest instead of being copied (large-repo storage guard).
//
// Retention: BeginTurn wipes this tracker's prior turn dirs (see
// wipePriorTurnsLocked), bounding a live session to the current turn.
// Cross-session pruning (improve8-batch-d Item 3, audit9 candidate 9):
// NewTracker prunes sibling session-<nano> shadow dirs whose verified
// activity is older than DefaultShadowRetention — named/reattachable
// session dirs are never touched. See pruneStaleShadowSiblings.
const (
	DefaultMaxFileBytes  = 10 << 20 // mirrors internal/tool/backup.go's 10 MiB cap
	DefaultMaxTotalBytes = 256 << 20
	// DefaultShadowRetention bounds how long a stale sibling shadow dir
	// may survive cross-session pruning at tracker creation. Tuneable by
	// editing this one constant; there is deliberately no settings/env
	// surface. Conservative default: a week of total inactivity (session
	// dir, every turn dir, and every manifest CreatedAt) must pass before
	// a verified-owned ephemeral dir is removed.
	DefaultShadowRetention = 7 * 24 * time.Hour
)

// Hunk is one unified-diff hunk for one file, with a stable ID and a
// self-contained Patch (file headers + hunk) suitable for `git apply`.
type Hunk struct {
	ID       string `json:"id"`
	File     string `json:"file"`
	Header   string `json:"header"` // "@@ -a,b +c,d @@ ..."
	OldStart int    `json:"old_start"`
	OldLines int    `json:"old_lines"`
	NewStart int    `json:"new_start"`
	NewLines int    `json:"new_lines"`
	Added    int    `json:"added"`
	Removed  int    `json:"removed"`
	Patch    string `json:"patch"`
	Decision string `json:"decision,omitempty"` // "", "accepted", "rejected"
}

// SkippedFile records a file the shadow snapshot deliberately did not copy.
type SkippedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Manifest is the on-disk per-turn record stored in the session-private
// shadow directory (user state, never inside the repo tree).
type Manifest struct {
	SessionID    string        `json:"session_id"`
	Root         string        `json:"root"`
	Turn         int           `json:"turn"`
	Head         string        `json:"head,omitempty"`
	PreDirty     []string      `json:"pre_dirty,omitempty"`
	AgentFiles   []string      `json:"agent_files,omitempty"`
	AbsentBefore []string      `json:"absent_before,omitempty"`
	Skipped      []SkippedFile `json:"skipped,omitempty"`
	CreatedAt    time.Time     `json:"created_at"`
}

// Tracker is the per-session agent patch-set tracker. It is safe for
// concurrent use by parallel tool calls.
type Tracker struct {
	mu                      sync.Mutex
	root                    string // abs repo root (discovered at BeginTurn if unset)
	sessionID               string
	shadowRoot              string // <StateDir>/shadow/<sessionID>
	turn                    int
	head                    string
	preDirty                map[string]bool
	agentFiles              map[string]bool
	absentBefore            map[string]bool
	baselineDone            map[string]bool // baseline copy taken (or determined absent)
	direct, deleted, unsafe map[string]bool
	decisions               map[string]string
	skipped                 []SkippedFile
	bytesCopied             int64
	maxFileBytes            int64
	maxTotalBytes           int64
	// closed is set terminally by Close: later hooks are no-ops so a
	// racing goroutine cannot recreate the shadow tree after removal.
	closed bool
}

// NewTracker creates a tracker for sessionID rooted at root ("" = discover
// the git top-level lazily, falling back to the working directory).
// shadowRoot "" defaults to storage.StateDir()/shadow/<sessionID>.
// Creating a tracker also prunes stale sibling shadow dirs (see
// pruneStaleShadowSiblings); prune failures are ignored so housekeeping can
// never fail session startup.
func NewTracker(root, sessionID string) *Tracker {
	if sessionID == "" {
		sessionID = fmt.Sprintf("session-%d", time.Now().UnixNano())
	}
	if abs, err := filepath.Abs(root); err == nil && root != "" {
		root = abs
	}
	shadowRoot := filepath.Join(storage.StateDir(), "shadow", sessionID)
	pruneStaleShadowSiblings(filepath.Dir(shadowRoot), sessionID, time.Now(), DefaultShadowRetention)
	return makeTracker(root, sessionID, shadowRoot)
}

// NewTrackerWithShadow is NewTracker with an explicit shadow root (tests).
// It deliberately does NOT prune: an explicit/test root must never trigger
// housekeeping against the real state-dir shadow tree.
func NewTrackerWithShadow(root, sessionID, shadowRoot string) *Tracker {
	if sessionID == "" {
		sessionID = fmt.Sprintf("session-%d", time.Now().UnixNano())
	}
	if abs, err := filepath.Abs(root); err == nil && root != "" {
		root = abs
	}
	if shadowRoot == "" {
		shadowRoot = filepath.Join(storage.StateDir(), "shadow", sessionID)
	}
	return makeTracker(root, sessionID, shadowRoot)
}

func makeTracker(root, sessionID, shadowRoot string) *Tracker {
	return &Tracker{
		root:         root,
		sessionID:    sessionID,
		shadowRoot:   shadowRoot,
		preDirty:     map[string]bool{},
		agentFiles:   map[string]bool{},
		absentBefore: map[string]bool{},
		baselineDone: map[string]bool{},
		direct:       map[string]bool{}, deleted: map[string]bool{}, unsafe: map[string]bool{},
		decisions:     map[string]string{},
		maxFileBytes:  DefaultMaxFileBytes,
		maxTotalBytes: DefaultMaxTotalBytes,
	}
}

// SetCaps overrides the shadow size guards (zero keeps the default).
func (t *Tracker) SetCaps(maxFile, maxTotal int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if maxFile > 0 {
		t.maxFileBytes = maxFile
	}
	if maxTotal > 0 {
		t.maxTotalBytes = maxTotal
	}
}

// SessionID returns the tracker's session identifier (used in the
// Reflect-Session ship trailer when the host has no better ID).
func (t *Tracker) SessionID() string { return t.sessionID }

// Root returns the tracked repo root (after BeginTurn discovery).
func (t *Tracker) Root() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.root
}

// ShadowRoot returns the session-private shadow directory.
func (t *Tracker) ShadowRoot() string { return t.shadowRoot }

// Turn returns the current turn number (0 before the first BeginTurn).
func (t *Tracker) Turn() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.turn
}

// AgentFiles returns the sorted repo-relative files the agent touched this turn.
func (t *Tracker) AgentFiles() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return sortedKeys(t.agentFiles)
}

// PreDirtyFiles returns the sorted files dirty before this turn began.
func (t *Tracker) PreDirtyFiles() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return sortedKeys(t.preDirty)
}

// Decisions returns a copy of hunk ID → "accepted"/"rejected".
func (t *Tracker) Decisions() map[string]string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]string, len(t.decisions))
	for k, v := range t.decisions {
		out[k] = v
	}
	return out
}

// Skipped returns files the shadow deliberately did not copy, with reasons.
func (t *Tracker) Skipped() []SkippedFile {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]SkippedFile(nil), t.skipped...)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// discoverRoot resolves the git top-level under root (or cwd).
func (t *Tracker) discoverRoot(ctx context.Context) string {
	dir := t.root
	if dir == "" {
		dir, _ = os.Getwd()
	}
	out, err := gitOutput(ctx, dir, "rev-parse", "--show-toplevel")
	if err == nil && strings.TrimSpace(out) != "" {
		if abs, aerr := filepath.Abs(strings.TrimSpace(out)); aerr == nil {
			return abs
		}
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// BeginTurn starts a new turn: resets the per-turn patch set, captures HEAD
// and the pre-existing dirty set, and shadow-copies dirty files' current
// (pre-agent) content into baseline/ so user edits are preserved even if the
// agent later edits the same file. Failures are soft: attribution falls back
// to HEAD baselines.
func (t *Tracker) BeginTurn(ctx context.Context) error {
	root := t.discoverRoot(ctx)
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.root = root
	priorTurn := t.turn
	t.turn++
	t.head = ""
	t.preDirty = map[string]bool{}
	t.agentFiles = map[string]bool{}
	t.absentBefore = map[string]bool{}
	t.baselineDone = map[string]bool{}
	t.direct, t.deleted, t.unsafe = map[string]bool{}, map[string]bool{}, map[string]bool{}
	t.decisions = map[string]string{}
	t.skipped = nil
	t.bytesCopied = 0
	// Wipe prior turn dirs inside the same critical section that rolls
	// the turn over, so no concurrent hook can write a prior-turn dir
	// mid-wipe. Readers only ever use the current turn.
	t.wipePriorTurnsLocked(priorTurn)
	t.mu.Unlock()

	if out, err := gitOutput(ctx, root, "rev-parse", "HEAD"); err == nil {
		t.mu.Lock()
		t.head = strings.TrimSpace(out)
		t.mu.Unlock()
	}
	dirty, err := StatusPaths(ctx, root)
	if err == nil {
		for _, p := range dirty {
			t.mu.Lock()
			t.preDirty[p] = true
			t.mu.Unlock()
			// Capture pre-agent content now (best effort, cap-guarded).
			t.captureBaselineLocked(filepath.Join(root, p), true)
		}
	}
	_ = t.saveManifestLocked()
	return nil
}

// parseTurnDirName reports whether name is exactly "turn-<n>" in canonical
// decimal form (no sign, no leading zeros) and returns n.
func parseTurnDirName(name string) (int, bool) {
	suffix, ok := strings.CutPrefix(name, "turn-")
	if !ok || suffix == "" {
		return 0, false
	}
	n, err := strconv.Atoi(suffix)
	if err != nil || n < 1 || strconv.Itoa(n) != suffix {
		return 0, false
	}
	return n, true
}

// ownedTurnDir reports whether dir is a turn dir this tracker created for
// sessionID. dir must be a real (non-symlink) directory; when a manifest
// is present it must match sessionID and the turn number, and a missing
// manifest is accepted only when n <= maxTurn, i.e. the turn was begun by
// this tracker instance in this process (manifest save is best-effort).
func ownedTurnDir(dir, sessionID string, n, maxTurn int) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	minfo, err := os.Lstat(manifestPath)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) && n >= 1 && n <= maxTurn
	}
	if minfo.Mode()&os.ModeSymlink != 0 || minfo.IsDir() {
		return false
	}
	data, err := os.ReadFile(manifestPath) // #nosec G304 -- path built from internal shadow root + verified turn name
	if err != nil {
		return false
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return false
	}
	return m.SessionID == sessionID && m.Turn == n
}

// shadowRootClean returns the cleaned shadow root when it is safe to act
// on at all (non-empty, not "." and not the filesystem root).
func (t *Tracker) shadowRootClean() (string, bool) {
	if t.shadowRoot == "" {
		return "", false
	}
	clean := filepath.Clean(t.shadowRoot)
	if clean == "." || clean == string(filepath.Separator) {
		return "", false
	}
	return clean, true
}

// wipePriorTurnsLocked deletes turn dirs 1..prior owned by this tracker.
// Caller holds t.mu. Best-effort: unverifiable entries are left in place,
// never guessed at, and nothing outside the shadow root is touched.
func (t *Tracker) wipePriorTurnsLocked(prior int) {
	root, ok := t.shadowRootClean()
	if !ok || prior < 1 {
		return
	}
	for n := 1; n <= prior; n++ {
		name := fmt.Sprintf("turn-%d", n)
		dir := filepath.Join(root, name)
		if filepath.Dir(dir) != root {
			continue
		}
		if !ownedTurnDir(dir, t.sessionID, n, prior) {
			continue
		}
		_ = os.RemoveAll(dir)
	}
}

// Close is terminal: it marks the tracker closed (later hooks, BeginTurn
// and SaveManifest become no-ops so nothing recreates the tree) and
// removes the whole session shadow root, but only when ownership
// verifies for every entry. The root's base name must equal the session
// ID (a bare path element), and every entry must be a non-symlink
// turn-<n> dir owned per ownedTurnDir with n <= the current turn. Any
// unverifiable entry aborts the removal entirely — nothing is deleted.
// Callers decide whether a tracker is dead; the daemon only calls Close
// for ephemeral session-<nano> trackers it minted per request.
func (t *Tracker) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	root, ok := t.shadowRootClean()
	if !ok || t.sessionID == "" || filepath.Base(t.sessionID) != t.sessionID {
		return fmt.Errorf("hunkreview: refusing to remove shadow root %q for session %q", t.shadowRoot, t.sessionID)
	}
	if filepath.Base(root) != t.sessionID {
		return fmt.Errorf("hunkreview: refusing to remove shadow root %q: base does not match session %q", root, t.sessionID)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("hunkreview: read shadow root %q: %w", root, err)
	}
	for _, e := range entries {
		n, isTurn := parseTurnDirName(e.Name())
		dir := filepath.Join(root, e.Name())
		if !isTurn || filepath.Dir(dir) != root || !ownedTurnDir(dir, t.sessionID, n, t.turn) {
			return fmt.Errorf("hunkreview: refusing to remove shadow root %q: unverifiable entry %q", root, e.Name())
		}
	}
	if err := os.RemoveAll(root); err != nil {
		return fmt.Errorf("hunkreview: remove shadow root %q: %w", root, err)
	}
	return nil
}

// parseEphemeralSessionName reports whether name is a canonical ephemeral
// session ID — "session-<unixnano>" decimal with no leading zeros, the
// shape NewTracker mints for a "" ID and the daemon treats as ephemeral
// (internal/daemon isEphemeralHunkSessionID, there without the canonicity
// requirement). Named session IDs never match: their shadow dirs may be
// reattached to by a later process (/hunks reattaches by session ID), so
// cross-session pruning must not touch them.
func parseEphemeralSessionName(name string) bool {
	suffix, ok := strings.CutPrefix(name, "session-")
	if !ok || suffix == "" {
		return false
	}
	n, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != suffix {
		return false
	}
	return true
}

// staleOwnedShadowDir reports whether dir is a prune candidate: a real
// (non-symlink) session dir whose every entry is a non-symlink canonical
// turn-<n> dir owned by sessionID per the Close ownership rules — with one
// hardening: the manifest must be present and parse (Close accepts a
// manifest-less current-turn dir only because it knows its own in-process
// turn counter; cross-session there is no such knowledge, so a missing
// manifest means doubt, and doubt means keep). Age is checked on the
// session dir mtime first (the cheap gate), then every turn dir mtime and
// every manifest CreatedAt must also predate cutoff. An empty session dir
// has no ownership evidence and is kept.
func staleOwnedShadowDir(dir, sessionID string, cutoff time.Time) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !info.ModTime().Before(cutoff) {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		n, isTurn := parseTurnDirName(e.Name())
		if !isTurn {
			return false
		}
		tdir := filepath.Join(dir, e.Name())
		if filepath.Dir(tdir) != dir {
			return false
		}
		tinfo, err := os.Lstat(tdir)
		if err != nil || !tinfo.IsDir() || tinfo.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if !tinfo.ModTime().Before(cutoff) {
			return false
		}
		mm, ok := ownedTurnManifest(tdir, sessionID, n)
		if !ok || mm.CreatedAt.IsZero() || !mm.CreatedAt.Before(cutoff) {
			return false
		}
	}
	return true
}

// ownedTurnManifest reads and ownership-verifies one turn dir's manifest:
// it must be a regular non-symlink file, parse as JSON, and name
// sessionID/turn n. Shared shape with ownedTurnDir, but stricter on a
// missing manifest (see staleOwnedShadowDir).
func ownedTurnManifest(dir, sessionID string, n int) (Manifest, bool) {
	manifestPath := filepath.Join(dir, "manifest.json")
	minfo, err := os.Lstat(manifestPath)
	if err != nil || minfo.Mode()&os.ModeSymlink != 0 || minfo.IsDir() {
		return Manifest{}, false
	}
	data, err := os.ReadFile(manifestPath) // #nosec G304 -- path built from internal shadow root + verified turn name
	if err != nil {
		return Manifest{}, false
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, false
	}
	if m.SessionID != sessionID || m.Turn != n {
		return Manifest{}, false
	}
	return m, true
}

// pruneStaleShadowSiblings removes OTHER sessions' ephemeral shadow dirs
// under parentDir whose verified activity predates now−retention, and
// returns how many were removed. Best-effort by contract: any doubt about
// a dir (name, type, ownership, age, I/O) keeps it, the caller's own
// session dir is never touched, and errors are swallowed — callers treat
// pruning as housekeeping that must not fail session startup.
func pruneStaleShadowSiblings(parentDir, currentSessionID string, now time.Time, retention time.Duration) int {
	if retention <= 0 || parentDir == "" {
		return 0
	}
	parent := filepath.Clean(parentDir)
	if parent == "." || parent == string(filepath.Separator) {
		return 0
	}
	pinfo, err := os.Lstat(parent)
	if err != nil || !pinfo.IsDir() || pinfo.Mode()&os.ModeSymlink != 0 {
		return 0
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-retention)
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if name == currentSessionID || !parseEphemeralSessionName(name) {
			continue
		}
		dir := filepath.Join(parent, name)
		if filepath.Dir(dir) != parent || !staleOwnedShadowDir(dir, name, cutoff) {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			continue
		}
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			removed++
		}
	}
	return removed
}

// rel converts an absolute (or root-relative) path to a slash repo-relative
// path. Returns "" for paths outside the root.
func (t *Tracker) rel(path string) string {
	if path == "" {
		return ""
	}
	abs := path
	if !filepath.IsAbs(abs) {
		if a, err := filepath.Abs(abs); err == nil {
			abs = a
		}
	}
	abs = filepath.Clean(abs)
	root := t.root
	if root == "" {
		root, _ = filepath.Abs(".")
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

func (t *Tracker) turnDir() string {
	return filepath.Join(t.shadowRoot, fmt.Sprintf("turn-%d", t.turn))
}

func (t *Tracker) baselinePath(rel string) string {
	return filepath.Join(t.turnDir(), "baseline", filepath.FromSlash(rel))
}

func (t *Tracker) afterPath(rel string) string {
	return filepath.Join(t.turnDir(), "after", filepath.FromSlash(rel))
}

// copyCapped copies src to dst unless a guard trips. Caller holds t.mu.
// Returns true when copied. Symlinks, directories, oversize files, and
// budget overflow are recorded in skipped and return false.
func (t *Tracker) copyCapped(src, dst, rel string) bool {
	if t.closed {
		return false
	}
	info, err := os.Lstat(src)
	if err != nil {
		return false
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		t.skipped = append(t.skipped, SkippedFile{rel, "symlink skipped"})
		return false
	case !info.Mode().IsRegular():
		t.skipped = append(t.skipped, SkippedFile{rel, "non-regular file skipped"})
		return false
	case info.Size() > t.maxFileBytes:
		t.skipped = append(t.skipped, SkippedFile{rel, fmt.Sprintf("file too large for shadow (%d > %d bytes)", info.Size(), t.maxFileBytes)})
		return false
	case t.bytesCopied+info.Size() > t.maxTotalBytes:
		t.skipped = append(t.skipped, SkippedFile{rel, fmt.Sprintf("shadow storage cap reached (%d bytes)", t.maxTotalBytes)})
		return false
	}
	data, err := os.ReadFile(src) // #nosec G304 -- src is an agent-touched path already resolved inside the tracked root
	if err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return false
	}
	if err := safewrite.WriteFile(dst, data); err != nil {
		return false
	}
	_ = os.Chmod(dst, info.Mode().Perm()) // for RestoreBaseline
	t.bytesCopied += info.Size()
	return true
}

// captureBaselineLocked snapshots the file's current content as the turn
// baseline (first touch only). Caller must hold t.mu… except BeginTurn's
// unlocked best-effort loop, which re-acquires via captureBaseline.
func (t *Tracker) captureBaselineLocked(abs string, _ bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	return t.captureBaselineLockedInner(abs)
}

func (t *Tracker) captureBaselineLockedInner(abs string) bool {
	rel := t.rel(abs)
	if rel == "" || t.baselineDone[rel] {
		return t.baselineDone[rel]
	}
	t.baselineDone[rel] = true
	if err := safePath(t.root, rel); err != nil {
		t.skipped = append(t.skipped, SkippedFile{rel, err.Error()})
		return false
	}
	if _, err := os.Lstat(abs); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
		t.absentBefore[rel] = true
		return true
	}
	return t.copyCapped(abs, t.baselinePath(rel), rel)
}

// BeforeMutate is the tool-layer pre-write hook: capture the pre-agent
// baseline for a file the agent is about to modify, and mark it as
// agent-touched for this turn.
func (t *Tracker) BeforeMutate(path string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	rel := t.rel(path)
	if rel == "" {
		return
	}
	if !t.agentFiles[rel] {
		// The user may have saved again since BeginTurn.
		delete(t.baselineDone, rel)
		delete(t.absentBefore, rel)
		t.direct[rel] = true
		if !t.captureBaselineLockedInner(path) {
			t.unsafe[rel] = true
		}
	} else if safePath(t.root, rel) != nil || !t.matchesAfter(rel) {
		t.unsafe[rel] = true
	}
	t.agentFiles[rel] = true
	_ = t.saveManifestLocked()
}

// AfterMutate is the tool-layer post-write hook: shadow-snapshot the file's
// new content (after/) so a later restore/hunk computation has both sides.
func (t *Tracker) AfterMutate(path string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	rel := t.rel(path)
	if rel == "" {
		return
	}
	t.agentFiles[rel] = true
	if err := safePath(t.root, rel); err != nil {
		t.unsafe[rel] = true
	} else if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		t.deleted[rel] = true
	} else {
		t.deleted[rel] = false
		if !t.copyCapped(path, t.afterPath(rel), rel) {
			t.unsafe[rel] = true
		}
	}
	_ = t.saveManifestLocked()
}

// MutatingTools is the canonical set (lowercased, separators stripped) of
// tool names whose results carry agent file attribution. Patch and
// SmartCreate are wired through the Before/AfterFileMutate hooks like
// StructuredEdit, so their listing here is only an idempotent fallback
// for RecordToolResult; Patch's true baselines come from the hooks,
// since PathFromArgs cannot extract paths from its multi-file patch
// argument.
var MutatingTools = map[string]bool{
	"write": true, "writefile": true, "edit": true, "editfile": true,
	"structurededit": true, "multiedit": true, "notebookedit": true,
	"applypatch": true, "sed": true, "searchreplace": true,
	"patch": true, "smartcreate": true,
}

func normalizeToolName(name string) string {
	name = strings.ToLower(name)
	name = strings.ReplaceAll(name, "_", "")
	name = strings.ReplaceAll(name, "-", "")
	return name
}

// PathFromArgs extracts the primary file path from tool arguments.
func PathFromArgs(args map[string]any) string {
	if args == nil {
		return ""
	}
	for _, k := range []string{"path", "file_path", "filepath", "target", "file"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// RecordToolResult is the post-tool hook for tools not wired through the
// Before/AfterMutate file-tool hooks. On first sight of a file this turn it
// reconstructs the baseline from HEAD (exact for files that were clean at
// turn start; for pre-dirty files the BeginTurn baseline, when captured,
// wins). Shell commands never refresh after-images of earlier edits.
func (t *Tracker) RecordToolResult(ctx context.Context, toolName string, args map[string]any, isErr bool) {
	if t == nil || isErr {
		return
	}
	norm := normalizeToolName(toolName)
	if !MutatingTools[norm] {
		return
	}
	p := PathFromArgs(args)
	if p == "" {
		return
	}
	// Tools wired through BeforeMutate already captured the true baseline;
	// only fill it from HEAD when missing.
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	rel := t.rel(p)
	if rel == "" {
		t.mu.Unlock()
		return
	}
	if t.direct[rel] {
		t.mu.Unlock()
		return // Already captured by the tool, before any later hooks.
	}
	t.agentFiles[rel] = true
	needBaseline := !t.baselineDone[rel]
	root := t.root
	t.mu.Unlock()
	if needBaseline {
		if headContent, err := gitShowFile(ctx, root, rel); err == nil {
			t.mu.Lock()
			if !t.closed && !t.baselineDone[rel] {
				t.baselineDone[rel] = true
				dst := t.baselinePath(rel)
				if int64(len(headContent)) <= t.maxFileBytes && t.bytesCopied+int64(len(headContent)) <= t.maxTotalBytes {
					if err := os.MkdirAll(filepath.Dir(dst), 0o750); err == nil && safewrite.WriteFile(dst, headContent) == nil {
						t.bytesCopied += int64(len(headContent))
					}
				} else {
					t.skipped = append(t.skipped, SkippedFile{rel, "file too large for shadow"})
				}
			}
			t.mu.Unlock()
		} else {
			t.mu.Lock()
			if !t.baselineDone[rel] {
				t.baselineDone[rel] = true
				// No HEAD version: treat as absent-before only when the
				// file is untracked-new; otherwise leave baseline missing
				// and Hunks falls back to `git diff HEAD`.
				if !t.preDirty[rel] {
					t.absentBefore[rel] = true
				}
			}
			t.mu.Unlock()
		}
	}
	t.AfterMutate(p)
}

// Manifest returns the current turn manifest snapshot.
func (t *Tracker) Manifest() Manifest {
	t.mu.Lock()
	defer t.mu.Unlock()
	return Manifest{
		SessionID:    t.sessionID,
		Root:         t.root,
		Turn:         t.turn,
		Head:         t.head,
		PreDirty:     sortedKeys(t.preDirty),
		AgentFiles:   sortedKeys(t.agentFiles),
		AbsentBefore: sortedKeys(t.absentBefore),
		Skipped:      append([]SkippedFile(nil), t.skipped...),
		CreatedAt:    time.Now(),
	}
}

func (t *Tracker) saveManifestLocked() error {
	if t.closed {
		return nil
	}
	m := Manifest{
		SessionID:    t.sessionID,
		Root:         t.root,
		Turn:         t.turn,
		Head:         t.head,
		PreDirty:     sortedKeys(t.preDirty),
		AgentFiles:   sortedKeys(t.agentFiles),
		AbsentBefore: sortedKeys(t.absentBefore),
		Skipped:      append([]SkippedFile(nil), t.skipped...),
		CreatedAt:    time.Now(),
	}
	dir := t.turnDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return safewrite.WriteFile(filepath.Join(dir, "manifest.json"), data)
}

// SaveManifest persists the current manifest (best effort from hooks).
func (t *Tracker) SaveManifest() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.saveManifestLocked()
}

// ─── git helpers ─────────────────────────────────────────────────────────────

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitcmd.Command(ctx, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func gitShowFile(ctx context.Context, dir, rel string) ([]byte, error) {
	cmd := gitcmd.Command(ctx, "show", "HEAD:"+rel)
	if dir != "" {
		cmd.Dir = dir
	}
	return cmd.Output()
}

// StatusPaths returns repo-relative paths with staged, unstaged, or
// untracked changes (`git status --porcelain=v1 -z --untracked-files=all`).
func StatusPaths(ctx context.Context, root string) ([]string, error) {
	cmd := gitcmd.Command(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if root != "" {
		cmd.Dir = root
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git status: %w", err)
	}
	var paths []string
	entries := strings.Split(string(out), "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		p := e[3:]
		xy := e[:2]
		paths = append(paths, p)
		if strings.ContainsRune(xy, 'R') || strings.ContainsRune(xy, 'C') {
			i++ // consume the source path entry
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// ─── hunks ───────────────────────────────────────────────────────────────────

// ParseDiff parses unified git diff output into hunks with self-contained
// patches. Non-diff lines are ignored.
func ParseDiff(diff string) []Hunk {
	var hunks []Hunk
	var fileHeader []string
	var curFile string
	lines := strings.Split(diff, "\n")
	for i := 0; i < len(lines); {
		line := lines[i]
		if strings.HasPrefix(line, "diff --git ") {
			fileHeader = []string{line}
			curFile = parseDiffFile(line)
			i++
			for i < len(lines) && !strings.HasPrefix(lines[i], "@@ ") && !strings.HasPrefix(lines[i], "diff --git ") {
				fileHeader = append(fileHeader, lines[i])
				i++
			}
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			header := line
			body := []string{line}
			added, removed := 0, 0
			for i++; i < len(lines); i++ {
				l := lines[i]
				if strings.HasPrefix(l, "@@ ") || strings.HasPrefix(l, "diff --git ") {
					break
				}
				body = append(body, l)
				switch {
				case strings.HasPrefix(l, "+"):
					added++
				case strings.HasPrefix(l, "-"):
					removed++
				}
			}
			oldStart, oldLines, newStart, newLines := parseHunkHeader(header)
			patch := strings.Join(append(append([]string{}, fileHeader...), body...), "\n") + "\n"
			sum := sha256.Sum256([]byte(curFile + "\n" + patch))
			hunks = append(hunks, Hunk{
				ID:       fmt.Sprintf("%x", sum)[:16],
				File:     curFile,
				Header:   header,
				OldStart: oldStart, OldLines: oldLines,
				NewStart: newStart, NewLines: newLines,
				Added: added, Removed: removed, Patch: patch,
			})
			continue
		}
		i++
	}
	return hunks
}

func parseDiffFile(line string) string {
	// "diff --git a/<path> b/<path>"
	rest := strings.TrimPrefix(line, "diff --git ")
	parts := strings.Fields(rest)
	if len(parts) == 2 {
		return strings.TrimPrefix(parts[1], "b/")
	}
	if len(parts) >= 1 {
		return strings.TrimPrefix(parts[len(parts)-1], "b/")
	}
	return ""
}

func parseHunkHeader(header string) (oldStart, oldLines, newStart, newLines int) {
	// @@ -a[,b] +c[,d] @@
	fields := strings.Fields(header)
	for _, f := range fields {
		if strings.HasPrefix(f, "-") {
			oldStart, oldLines = parseRange(f[1:])
		} else if strings.HasPrefix(f, "+") {
			newStart, newLines = parseRange(f[1:])
		}
	}
	return
}

func parseRange(s string) (start, count int) {
	if i := strings.IndexByte(s, ','); i >= 0 {
		start, _ = strconv.Atoi(s[:i])
		count, _ = strconv.Atoi(s[i+1:])
		return
	}
	start, _ = strconv.Atoi(s)
	return start, 1
}

// IncompleteFiles names touched paths that cannot be safely restored.
func (t *Tracker) IncompleteFiles() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return sortedKeys(t.unsafe)
}

// Hunks compares the baseline to the recorded tool after-image, never
// including edits the user made after the tool finished. See IncompleteFiles
// for every file the agent touched this turn. Decisions from Accept/Reject
// are annotated onto the returned hunks.
func (t *Tracker) Hunks(ctx context.Context) ([]Hunk, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var all []Hunk
	for _, rel := range sortedKeys(t.agentFiles) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := safePath(t.root, rel); err != nil {
			return nil, err
		}
		if t.unsafe[rel] {
			continue
		}
		if t.absentBefore[rel] && t.deleted[rel] {
			continue
		}
		oldPath, newPath := t.baselinePath(rel), t.afterPath(rel)
		if t.absentBefore[rel] {
			oldPath = "/dev/null"
		}
		if t.deleted[rel] {
			newPath = "/dev/null"
		}
		diff, err := gitNoIndexDiff(ctx, oldPath, newPath, rel)
		if err != nil {
			return nil, fmt.Errorf("cannot compare %q: %w", rel, err)
		}
		for _, h := range ParseDiff(diff) {
			h.File = rel
			// Reversing a sibling hunk changes the file index hash and may
			// shift new line numbers. The baseline coordinate and the patch
			// body still identify an accepted change.
			_, body, _ := strings.Cut(h.Patch, h.Header+"\n")
			key := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", rel, h.OldStart, strings.TrimRight(body, "\n"))))
			h.ID = fmt.Sprintf("%x", key[:8])
			if dec, ok := t.decisions[h.ID]; ok {
				h.Decision = dec
			}
			all = append(all, h)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].File != all[j].File {
			return all[i].File < all[j].File
		}
		return all[i].OldStart < all[j].OldStart
	})
	return all, nil
}

// gitNoIndexDiff returns a unified diff between two filesystem paths with
// headers rewritten to a/<rel> b/<rel> so the result is `git apply`-able.
func gitNoIndexDiff(ctx context.Context, oldPath, newPath, rel string) (string, error) {
	// --no-ext-diff: gitcmd sets diff.external= (empty) as a hardening
	// override, which makes --no-index die trying to run an empty external
	// diff program; --no-ext-diff wins over that config.
	cmd := gitcmd.Command(ctx, "diff", "--no-index", "--no-color", "--no-ext-diff", "--", oldPath, newPath)
	out, err := cmd.Output()
	if err != nil {
		// git diff exits 1 when differences exist — that is success here.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			return "", fmt.Errorf("git diff --no-index: %w", err)
		}
	}
	lines := strings.Split(string(out), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "@@ ") {
			break // content follows: there "--- x" is a removed line "-- x"
		}
		switch {
		case strings.HasPrefix(l, "diff --git "):
			lines[i] = "diff --git a/" + rel + " b/" + rel
		case strings.HasPrefix(l, "--- "):
			if oldPath != "/dev/null" {
				lines[i] = "--- a/" + rel
			}
		case strings.HasPrefix(l, "+++ "):
			if newPath != "/dev/null" {
				lines[i] = "+++ b/" + rel
			}
		}
	}
	return strings.Join(lines, "\n"), nil
}

// AcceptHunk records an accept decision for a hunk ID. Accepting does not
// modify the working tree; the hunk simply stays for Ship.
func (t *Tracker) AcceptHunk(id string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.decisions[id] = "accepted"
	_ = t.saveManifestLocked()
}

// RejectHunk reverse-applies exactly one agent hunk (`git apply --reverse`).
// Only the agent's baseline→current change for that hunk is undone; the
// user's own edits in the same file (present in the baseline) are preserved.
// On conflict git apply fails without modifying the file — the error is
// surfaced and both versions are kept.
func (t *Tracker) RejectHunk(ctx context.Context, id string) error {
	hunks, err := t.Hunks(ctx)
	if err != nil {
		return err
	}
	var target *Hunk
	for i := range hunks {
		if hunks[i].ID == id {
			target = &hunks[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("hunk %q not found in agent patch set", id)
	}
	t.mu.Lock()
	err = t.checkRestoreLocked(ctx, target.File)
	t.mu.Unlock()
	if err != nil {
		return err
	}
	cmd := gitcmd.Command(ctx, "apply", "--reverse", "--whitespace=nowarn")
	cmd.Dir = t.Root()
	cmd.Stdin = strings.NewReader(target.Patch)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("reject hunk %s (%s %s) conflicted — both versions kept: %s (%w)", id, target.File, target.Header, strings.TrimSpace(string(out)), err)
	}
	t.mu.Lock()
	t.decisions[id] = "rejected"
	t.mu.Unlock()
	// Refresh the after/ shadow for the touched file.
	t.AfterMutate(filepath.Join(t.Root(), filepath.FromSlash(target.File)))
	return nil
}

// RestoreBaseline restores every agent-touched file to its turn baseline
// (deleting files that did not exist before the agent created them). Files
// whose baseline was skipped (cap/symlink) are reported, not guessed at.
func (t *Tracker) RestoreBaseline(ctx context.Context) error {
	t.mu.Lock()
	root := t.root
	var files, problems []string
	// Preflight every restorable file. Files known to have no checkpoint
	// are reported separately from a later edit in a checkpointed file.
	for _, rel := range sortedKeys(t.agentFiles) {
		if t.unsafe[rel] {
			problems = append(problems, rel+": no baseline or no reliable after-image, skipped")
			continue
		}
		files = append(files, rel)
		if err := t.checkRestoreLocked(ctx, rel); err != nil {
			t.mu.Unlock()
			return err
		}
	}
	t.mu.Unlock()

	for _, rel := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		t.mu.Lock()
		err := t.checkRestoreLocked(ctx, rel)
		absent := t.absentBefore[rel]
		t.mu.Unlock()
		if err != nil {
			return err
		}
		if absent {
			if info, err := os.Lstat(abs); err == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					problems = append(problems, rel+": symlink, skipped")
					continue
				}
				if err := os.Remove(abs); err != nil {
					problems = append(problems, fmt.Sprintf("%s: %v", rel, err))
				} else {
					t.AfterMutate(abs)
				}
			}
			continue
		}
		base := t.baselinePath(rel)
		data, err := os.ReadFile(base) // #nosec G304 -- path built from internal shadow dir + tracked rel path
		if err != nil {
			problems = append(problems, rel+": no baseline in shadow (skipped at capture)")
			continue
		}
		if info, err := os.Lstat(abs); err == nil && info.Mode()&os.ModeSymlink != 0 {
			problems = append(problems, rel+": destination is a symlink, refused")
			continue
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		if err := safewrite.WriteFile(abs, data); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		if info, err := os.Stat(base); err == nil {
			if err := os.Chmod(abs, info.Mode().Perm()); err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", rel, err))
			}
		}
		t.AfterMutate(abs)
	}
	if len(problems) > 0 {
		return fmt.Errorf("shadow restore incomplete: %s", strings.Join(problems, "; "))
	}
	return nil
}
