package mission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/installtxn"
	"github.com/gofrs/flock"
)

// Serialize publication and confirmation, including the interval when a Git
// hook can see the new ref but update-ref has not yet returned.
func (m *Mission) lockDrafts() (*flock.Flock, error) {
	lock := flock.New(filepath.Join(m.draftDir(), "save.lock"))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("another draft save is in progress. Wait for it to finish")
	}
	return lock, nil
}

// Check under the mission's save lock. Never replace older evidence, even if
// a user removed the recovery branch and Git produced the exact same commit.
func (m *Mission) requireNewReport(commit string) error {
	_, err := os.Lstat(filepath.Join(m.draftDir(), commit+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		return errors.New("a recovery report already exists for this commit. Check mission lineage")
	}
	return err
}

// An empty old value in update-ref protects direct refs, but Git can replace
// a dangling symbolic ref. Check for that case before handing it any objects.
func draftRef(ctx context.Context, dir, branch string) (string, error) {
	ref := "refs/heads/" + branch
	_, err := reviewGit(ctx, dir, "symbolic-ref", "-q", "--no-recurse", ref)
	if err == nil {
		return "", errors.New("recovery branch is a symbolic reference")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return "", err
	}
	out, err := reviewGit(ctx, dir, "for-each-ref", "--format=%(refname) %(objectname) %(objecttype) %(symref)", ref)
	if err != nil || out == "" {
		return "", err
	}
	fields := strings.Fields(out)
	if len(fields) != 3 || fields[0] != ref || !fullObjectID.MatchString(fields[1]) || fields[2] != "commit" {
		return "", errors.New("expected a direct recovery branch pointing to a commit")
	}
	return fields[1], nil
}

func (m *Mission) publishDraft(ctx context.Context, g scratchGit, scratch string, d Draft, flush draftFlush) (Draft, error) {
	if err := os.MkdirAll(m.draftDir(), 0o700); err != nil {
		return Draft{}, err
	}
	lock, err := m.lockDrafts()
	if err != nil {
		return Draft{}, err
	}
	defer func() { _ = lock.Close() }()
	existing, err := draftRef(ctx, g.dir, d.Branch)
	if err != nil {
		return Draft{}, err
	}
	if existing != "" {
		return Draft{}, fmt.Errorf("recovery branch %s already exists. Check reflect mission lineage %s", d.Branch, m.ID)
	}
	if err := m.requireNewReport(d.Commit); err != nil {
		return Draft{}, err
	}
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return Draft{}, err
	}
	// The pending record has no authority to run a recheck. Only the final
	// .json file names a confirmed commit. Keep records on ambiguous errors.
	pending := filepath.Join(m.draftDir(), d.Commit+".pending")
	if err := installtxn.WriteFileAtomically(pending, data, 0o600); err != nil {
		return Draft{}, err
	}
	if err := flush.pending(m); err != nil {
		return Draft{}, errors.Join(fmt.Errorf("sync pending recovery report: %w", err), os.Remove(pending))
	}
	if err := g.publish(ctx, scratch, d, flush); err != nil {
		if tip, checkErr := draftRef(ctx, g.dir, d.Branch); checkErr == nil && tip == "" {
			return Draft{}, errors.Join(err, os.Remove(pending))
		}
		return Draft{}, fmt.Errorf("save outcome uncertain. Check reflect mission lineage %s: %w", m.ID, err)
	}
	return m.confirmDraft(ctx, g.dir, d, flush)
}

func (m *Mission) confirmDraft(ctx context.Context, dir string, d Draft, flush draftFlush) (Draft, error) {
	if err := flush.branch(ctx, dir, d); err != nil {
		return d, fmt.Errorf("recovery still unconfirmed. Inspect mission lineage: %w", err)
	}
	path := filepath.Join(m.draftDir(), d.Commit)
	if err := os.Rename(path+".pending", path+".json"); err != nil {
		return d, fmt.Errorf("branch %s exists. Retry the report with reflect mission recover %s --finish %s: %w", d.Branch, m.ID, d.Commit, err)
	}
	if err := flush(m.draftDir()); err != nil {
		return d, fmt.Errorf("branch %s exists at %s but report durability is uncertain. Check mission lineage before retrying: %w", d.Branch, d.Commit, err)
	}
	return d, nil
}

// FinishDraft confirms only a previously requested save. It never replays a
// filter, writes Git refs, or depends on the worker's current files.
func (m *Mission) FinishDraft(ctx context.Context, cwd, commit string) (Draft, error) {
	if !ValidMissionID(m.ID) || !fullObjectID.MatchString(commit) || m.Open {
		return Draft{}, errors.New("choose an unconfirmed commit from a stopped mission")
	}
	if err := m.checkDraftProject(cwd); err != nil {
		return Draft{}, err
	}
	lock, err := m.lockDrafts()
	if errors.Is(err, os.ErrNotExist) {
		return Draft{}, errors.New("no pending saves. Check mission lineage")
	}
	if err != nil {
		return Draft{}, err
	}
	defer func() { _ = lock.Close() }()
	d, err := m.readDraft(commit, ".pending")
	if errors.Is(err, os.ErrNotExist) {
		return Draft{}, errors.New("no pending save for this commit. Check mission lineage")
	}
	if err != nil {
		return Draft{}, err
	}
	if err := m.requireNewReport(commit); err != nil {
		return Draft{}, err
	}
	a, n, err := m.retainedAttempt(d.Feature, d.Attempt)
	if err != nil || n != d.Attempt || !fullObjectID.MatchString(a.Base) || (a.CommitID != "" && d.Base != a.CommitID) {
		return Draft{}, errors.New("pending save does not match this mission attempt")
	}
	if _, err := reviewGit(ctx, cwd, "merge-base", "--is-ancestor", a.Base, d.Base); err != nil {
		return Draft{}, fmt.Errorf("cannot confirm recovery base against the mission: %w", err)
	}
	// Verify both parent links and reconstruct the exact preview's branch
	// name from committed trees. A plausible branch name alone is insufficient.
	staged, parent := d.Base, d.Base
	if d.Staged != "" {
		staged = d.Staged
		if d.Staged != d.Commit {
			parent = d.Staged
		}
	}
	args := []string{"rev-parse", staged + "^{tree}", d.Commit + "^{tree}", d.Commit + "^@"}
	count := 3
	if parent != d.Base {
		count++
		args = append(args, d.Staged+"^@")
	}
	raw, err := reviewGit(ctx, cwd, args...)
	if err != nil {
		return Draft{}, fmt.Errorf("cannot verify saved objects. Inspect the branch and retained checkout: %w", err)
	}
	ids := strings.Fields(raw)
	if len(ids) != count || ids[2] != parent || ids[count-1] != d.Base || !fullObjectID.MatchString(ids[0]) || !fullObjectID.MatchString(ids[1]) {
		return Draft{}, errors.New("recovery commit history does not match the pending save")
	}
	key := m.draftKey(d, a, ids[0], ids[1])
	if d.Branch != "reflect-recovery/"+m.ID+"/"+key[:16] {
		return Draft{}, errors.New("pending branch does not match the reviewed draft")
	}
	flush := draftFlush(syncDraftPath)
	if err := flush.pending(m); err != nil {
		return Draft{}, err
	}
	if err := flush.objects(ctx, cwd, d); err != nil {
		return Draft{}, err
	}
	return m.confirmDraft(ctx, cwd, d, flush)
}
