package mission

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/verifyloop"
)

// Draft describes a preview or an explicitly saved copy of a retained checkout.
// Base is the checkout's HEAD at preview time. A separate staged commit preserves
// content that may no longer be present in the working copy.
type Draft struct {
	Feature string `json:"feature"`
	Attempt int    `json:"attempt"`
	Base    string `json:"base"`
	Branch  string `json:"branch,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Staged  string `json:"staged,omitempty"`
	Preview string `json:"-"`
	Key     string `json:"-"`
}

func (m *Mission) draftKey(d Draft, a Attempt, staged, final string) string {
	parts := []string{m.ID, d.Feature, strconv.Itoa(d.Attempt), a.Branch, d.Base, staged, final}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

func (m *Mission) retainedAttempt(feature string, number int) (Attempt, int, error) {
	if !ValidMissionID(m.ID) {
		return Attempt{}, 0, errors.New("invalid mission ID")
	}
	if m.Open {
		return Attempt{}, 0, errors.New("mission is still running")
	}
	for _, f := range m.Features {
		if f.ID != feature {
			continue
		}
		n := len(f.Attempts)
		if a, ok := m.Active[feature]; ok && (number == 0 || number == n+1) {
			return a, n + 1, nil
		}
		if number == 0 {
			number = n
		}
		if number > 0 && number <= n && f.Attempts[number-1].RepoPath != "" {
			return f.Attempts[number-1], number, nil
		}
	}
	return Attempt{}, 0, errors.New("no retained checkout for this selection. Check mission lineage for the feature and attempt")
}

func sameDirectory(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil || !first.IsDir() {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

func (m *Mission) checkDraftProject(cwd string) error {
	if !sameDirectory(cwd, m.Config.RepoDir) {
		return errors.New("return to the mission's original directory")
	}
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		if _, ok := os.LookupEnv(key); ok {
			return fmt.Errorf("unset %s before recovering a draft", key)
		}
	}
	return nil
}

// Validate both sides of the link. A stale path, copied archive, symlink or
// branch switch must never cause another checkout to be saved by mistake.
func (m *Mission) draftHead(ctx context.Context, cwd string, a Attempt) (string, error) {
	if err := m.checkDraftProject(cwd); err != nil {
		return "", err
	}
	dir := a.RepoPath
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !sameDirectory(filepath.Dir(dir), filepath.Join(storage.StateDir(), "mission-worktrees")) {
		return "", errors.New("retained checkout is missing or has moved")
	}
	common, err := reviewGit(ctx, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	other, err := reviewGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || !sameDirectory(common, other) {
		return "", errors.New("checkout belongs to a different repository")
	}
	root, err := reviewGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil || !sameDirectory(root, dir) {
		return "", errors.New("invalid checkout root")
	}
	branch, err := reviewGit(ctx, dir, "symbolic-ref", "HEAD")
	if err != nil || branch != "refs/heads/"+a.Branch || !strings.HasPrefix(a.Branch, "reflect-mission/"+m.ID+"/") {
		return "", errors.New("checkout is no longer on the recorded worker branch")
	}
	head, err := reviewGit(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err != nil || !fullObjectID.MatchString(head) || !fullObjectID.MatchString(a.Base) {
		return "", errors.New("cannot identify the retained revision")
	}
	if a.CommitID != "" && head != a.CommitID {
		return "", errors.New("checkout commit changed since the mission stopped")
	}
	if _, err := reviewGit(ctx, dir, "merge-base", "--is-ancestor", a.Base, head); err != nil {
		return "", errors.New("checkout no longer descends from its recorded base")
	}
	return head, nil
}

// scratchGit overlays a private index and private object database. Preview
// cannot stage user files or leave untracked contents in the repository.
type scratchGit struct {
	dir string
	env []string
}

func (g scratchGit) run(ctx context.Context, in io.Reader, out io.Writer, args ...string) (string, error) {
	options := []string{"--no-replace-objects", "-c", "core.fsmonitor=false", "-c", "core.splitIndex=false"}
	// Do not send index-change notifications for the private index.
	// Publication still observes the repository's reference hooks.
	if len(g.env) > 0 {
		options = append(options, "-c", "core.hooksPath="+os.DevNull)
	}
	// #nosec G204 -- fixed git executable; args are internal mission parameters, not shell-invoked
	cmd := exec.CommandContext(ctx, "git", append(options, args...)...)
	cmd.Dir = g.dir
	cmd.Env = append(cmd.Environ(), g.env...)
	var stdout, diagnostic reviewOutput
	if out == nil {
		out = &stdout
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, &diagnostic
	err := procgroup.Run(cmd)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w %s", args[0], err, verifyloop.Snippet(diagnostic.String(), 500))
	}
	if stdout.truncated {
		return "", errors.New("draft preview exceeds 1 MiB. Use --stat and inspect large files in the checkout")
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}

func (g scratchGit) git(ctx context.Context, args ...string) (string, error) {
	return g.run(ctx, nil, nil, args...)
}

// Read the tag of each NUL-delimited ls-files -v record without buffering
// every tracked path. Lowercase tags indicate assume-unchanged, S indicates
// skip-worktree. git add can silently omit a newer version in either case.
type draftIndexScan struct {
	inRecord bool
	hidden   bool
}

func (s *draftIndexScan) Write(p []byte) (int, error) {
	for _, c := range p {
		if !s.inRecord && (c == 'S' || (c >= 'a' && c <= 'z')) {
			s.hidden = true
		}
		s.inRecord = c != 0
	}
	return len(p), nil
}

// A gitlink saves a nested repository revision but none of its files.
// Do not claim that a draft preserved changes inside that repository.
func (g scratchGit) checkNested(ctx context.Context, args ...string) error {
	raw, err := g.git(ctx, args...)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(raw, "\n") {
		modes := strings.Fields(line)
		if len(modes) >= 2 && (modes[0] == ":160000" || modes[1] == "160000") {
			return errors.New("nested Git changes need separate recovery. Inspect the nested repository before saving")
		}
	}
	return nil
}

// Save only the objects reachable from the approved commits. The branch
// creation is exclusive, so an existing recovery is never moved or replaced.
func (g scratchGit) publish(ctx context.Context, scratch string, d Draft, flush draftFlush) error {
	pack, err := os.CreateTemp(scratch, "recovery-*.pack")
	if err != nil {
		return err
	}
	defer func() { _ = pack.Close() }()
	if _, err = g.run(ctx, strings.NewReader(d.Commit+"\n^"+d.Base+"\n"), pack, "pack-objects", "--quiet", "--stdout", "--revs"); err != nil {
		return err
	}
	if _, err = pack.Seek(0, io.SeekStart); err != nil {
		return err
	}
	repo := scratchGit{dir: g.dir}
	if _, err = repo.run(ctx, pack, nil, "-c", "core.fsync=all", "-c", "core.fsyncMethod=fsync", "unpack-objects", "-q"); err != nil {
		return err
	}
	if err := flush.objects(ctx, g.dir, d); err != nil {
		return fmt.Errorf("sync recovery objects: %w", err)
	}
	_, err = repo.git(ctx, "-c", "core.fsync=all", "-c", "core.fsyncMethod=fsync", "update-ref", "--no-deref", "refs/heads/"+d.Branch, d.Commit, "")
	return err
}

// RecoverDraft compares the index and working tree to the worker's HEAD.
// Without a matching preview key it never publishes objects or refs.
func (m *Mission) RecoverDraft(ctx context.Context, cwd, feature string, attempt int, stat bool, save string) (Draft, error) {
	return m.recoverDraft(ctx, cwd, feature, attempt, stat, save, syncDraftPath)
}

func (m *Mission) recoverDraft(ctx context.Context, cwd, feature string, attempt int, stat bool, save string, flush draftFlush) (Draft, error) {
	a, n, err := m.retainedAttempt(feature, attempt)
	if err != nil {
		return Draft{}, err
	}
	head, err := m.draftHead(ctx, cwd, a)
	if err != nil {
		return Draft{}, err
	}
	d := Draft{Feature: feature, Attempt: n, Base: head}
	scratch, err := os.MkdirTemp("", "reflect-draft-")
	if err != nil {
		return Draft{}, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	objects := filepath.Join(scratch, "objects")
	if err = os.Mkdir(objects, 0o700); err != nil {
		return Draft{}, err
	}
	dir := a.RepoPath
	repoObjects, err := reviewGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return Draft{}, err
	}
	index, err := reviewGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return Draft{}, err
	}
	raw, err := os.ReadFile(index)
	if err != nil {
		return Draft{}, err
	}
	copyPath := filepath.Join(scratch, "index")
	if err = os.WriteFile(copyPath, raw, 0o600); err != nil {
		return Draft{}, err
	}
	g := scratchGit{dir: dir, env: []string{"GIT_INDEX_FILE=" + copyPath, "GIT_OBJECT_DIRECTORY=" + objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strconv.Quote(repoObjects), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"}}
	var scan draftIndexScan
	if _, err = g.run(ctx, nil, &scan, "ls-files", "-v", "-z"); err != nil {
		return Draft{}, err
	}
	if scan.hidden {
		return Draft{}, errors.New("index flags may hide edits. Inspect assume-unchanged or skip-worktree files with git ls-files -v in the retained checkout")
	}
	original, err := g.git(ctx, "rev-parse", head+"^{tree}")
	if err != nil {
		return Draft{}, err
	}
	staged, err := g.git(ctx, "write-tree")
	if err != nil {
		return Draft{}, fmt.Errorf("cannot capture the index. Inspect unresolved conflicts: %w", err)
	}
	if _, err = g.git(ctx, "add", "-A", "--", "."); err != nil {
		return Draft{}, err
	}
	final, err := g.git(ctx, "write-tree")
	if err != nil {
		return Draft{}, err
	}
	if err := g.checkNested(ctx, "diff-files", "--raw", "--ignore-submodules=none", "--no-ext-diff", "--no-textconv"); err != nil {
		return Draft{}, err
	}
	if original == staged && staged == final {
		return Draft{}, errors.New("no uncommitted changes to save")
	}
	d.Key = m.draftKey(d, a, staged, final)
	if save != "" && save != d.Key {
		return Draft{}, errors.New("draft differs from the preview. Review it again before saving")
	}
	parent := head
	var preview strings.Builder
	for _, step := range []struct{ from, to, label string }{{original, staged, "Staged changes"}, {staged, final, "Working tree changes"}} {
		if step.from == step.to {
			continue
		}
		if err := g.checkNested(ctx, "diff-tree", "-r", "--raw", "--ignore-submodules=none", "--no-ext-diff", "--no-textconv", step.from, step.to); err != nil {
			return Draft{}, err
		}
		if save == "" {
			args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--stat"}
			if !stat {
				args = append(args, "--patch")
			}
			delta, err := g.git(ctx, append(args, step.from, step.to, "--")...)
			if err != nil {
				return Draft{}, err
			}
			fmt.Fprintf(&preview, "%s\n%s\n", step.label, verifyloop.Redact(delta))
			continue
		}

		commit, err := g.git(ctx, "-c", "user.name=Reflect", "-c", "user.email=reflect@localhost", "commit-tree", step.to, "-p", parent, "-m", step.label+" from mission "+m.ID+" ("+feature+")")
		if err != nil {
			return Draft{}, err
		}
		if !fullObjectID.MatchString(commit) {
			return Draft{}, errors.New("invalid recovery commit")
		}
		parent = commit
		if step.to == staged {
			d.Staged = commit
		}
	}
	if save == "" {
		d.Preview = preview.String()
		return d, nil
	}
	current, err := m.draftHead(ctx, cwd, a)
	if err != nil || current != head {
		return Draft{}, errors.New("checkout changed while saving. Review it again")
	}
	d.Commit = parent
	d.Branch = "reflect-recovery/" + m.ID + "/" + d.Key[:16]
	return m.publishDraft(ctx, g, scratch, d, flush)
}

func (m *Mission) draftDir() string {
	return filepath.Join(storage.StateDir(), "missions", m.ID, "drafts")
}

// The archived pointer is independent of the mutable branch. A check always
// uses the exact recovery commit, even if a branch subsequently moves.
func (m *Mission) RecoveryTarget(dir, commit string) (Draft, error) {
	if !ValidMissionID(m.ID) || !fullObjectID.MatchString(commit) {
		return Draft{}, errors.New("select a recorded recovery commit from the original project")
	}
	if err := m.checkDraftProject(dir); err != nil {
		return Draft{}, err
	}
	d, err := m.readDraft(commit, ".json")
	if errors.Is(err, os.ErrNotExist) {
		if _, pendingErr := m.readDraft(commit, ".pending"); pendingErr == nil {
			return Draft{}, fmt.Errorf("save unconfirmed. After the writer stops, run reflect mission recover %s --finish %s", m.ID, commit)
		}
		return Draft{}, errors.New("no recorded recovery for this commit. Check mission lineage")
	}
	return d, err
}

func (m *Mission) readDraft(commit, suffix string) (Draft, error) {
	if !fullObjectID.MatchString(commit) {
		return Draft{}, errors.New("use the full recovery commit ID from mission lineage")
	}
	path := filepath.Join(m.draftDir(), commit+suffix)
	info, err := os.Lstat(path)
	if err != nil {
		return Draft{}, err
	}
	if !info.Mode().IsRegular() {
		return Draft{}, errors.New("invalid recovery record")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Draft{}, err
	}
	var d Draft
	if err = json.Unmarshal(data, &d); err != nil {
		return Draft{}, err
	}
	if d.Commit != commit || !fullObjectID.MatchString(d.Base) || (d.Staged != "" && !fullObjectID.MatchString(d.Staged)) {
		return Draft{}, errors.New("invalid recovery record")
	}
	return d, nil
}

func (m *Mission) RecoveryHistory() (string, error) {
	if !ValidMissionID(m.ID) {
		return "", errors.New("invalid mission ID")
	}
	entries, err := os.ReadDir(m.draftDir())
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var b, pending, warnings strings.Builder
	for _, entry := range entries {
		ext := filepath.Ext(entry.Name())
		if !entry.Type().IsRegular() || (ext != ".json" && ext != ".pending") {
			continue
		}
		commit := strings.TrimSuffix(entry.Name(), ext)
		d, err := m.readDraft(commit, ext)
		if ext == ".pending" && errors.Is(err, os.ErrNotExist) {
			// A concurrent writer may have just finalized or rejected this save.
			d, err = m.readDraft(commit, ".json")
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			ext = ".json"
		}
		if err != nil {
			fmt.Fprintf(&warnings, "\nUnreadable recovery record %q. Inspect the local archive and Git branches.\n", entry.Name())
			continue
		}
		if ext == ".pending" {
			if pending.Len() == 0 {
				pending.WriteString("\n## Unconfirmed draft saves\n\nWait for any running save to stop. Confirm only if the branch still points to the listed commit.\n\n")
			}
			fmt.Fprintf(&pending, "- %s attempt %d · %s\n  reflect mission recover %s --finish %s\n", d.Feature, d.Attempt, d.Branch, m.ID, d.Commit)
			continue
		}
		if b.Len() == 0 {
			b.WriteString("\n## Recovered drafts\n\n")
		}
		fmt.Fprintf(&b, "- %s attempt %d · %s · %s\n", d.Feature, d.Attempt, d.Branch, d.Commit)
		if d.Staged != "" && d.Staged != d.Commit {
			fmt.Fprintf(&b, "  Staged revision: %s\n", d.Staged)
		}
	}
	return verifyloop.Redact(b.String() + pending.String() + warnings.String()), nil
}
