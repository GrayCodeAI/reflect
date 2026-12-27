package mission

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func draftFixture(t *testing.T) (*Mission, string, func(...string) string) {
	t.Helper()
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	repo, git := reviewRepo(t)
	base := git("rev-parse", "HEAD")
	m := New("test", Config{RepoDir: repo, BaseBranch: base})
	branch := "reflect-mission/" + m.ID + "/feat-1/attempt-1"
	wt, err := createWorktree(t.Context(), repo, base, branch)
	if err != nil {
		t.Fatal(err)
	}
	m.Features = []Feature{{ID: "feat-1", Attempts: []Attempt{{Branch: branch, Base: base, CommitID: base, RepoPath: wt}}}}
	return m, wt, git
}

func TestMissionDraftPreservesBothVersionsAndIndexes(t *testing.T) {
	m, dir, git := draftFixture(t)
	write := func(file, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	repo := m.Config.RepoDir
	ctx := t.Context()
	write("doc", "staged\n")
	git("-C", dir, "add", "doc")
	write("doc", "unstaged\n")
	write(".gitignore", "ignored\n")
	write("ignored", "ignore me")
	write("extra", "password=fixture-secret\n")
	if err := os.WriteFile(filepath.Join(repo, "manual"), []byte("my work"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "manual")
	real := git("ls-files", "--stage")
	staged := git("-C", dir, "ls-files", "--stage")
	objects := git("count-objects")
	preview, err := m.RecoverDraft(ctx, repo, "feat-1", 0, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if preview.Key == "" || !strings.Contains(preview.Preview, "+staged") || !strings.Contains(preview.Preview, "+unstaged") || strings.Contains(preview.Preview, "fixture-secret") {
		t.Fatalf("preview %q", preview.Preview)
	}
	if objects != git("count-objects") {
		t.Fatal("preview added objects")
	}
	write("doc", "later\n")
	if _, err := m.RecoverDraft(ctx, repo, "feat-1", 1, false, preview.Key); err == nil {
		t.Fatal("accepted stale preview")
	}
	if git("branch", "--list", "reflect-recovery/*") != "" || objects != git("count-objects") {
		t.Fatal("stale save published objects or branch")
	}
	fresh, err := m.RecoverDraft(ctx, repo, "feat-1", 1, true, "")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := m.RecoverDraft(ctx, repo, "feat-1", 1, false, fresh.Key)
	if err != nil {
		t.Fatal(err)
	}
	if git("rev-parse", saved.Branch) != saved.Commit || git("show", saved.Commit+":doc") != "later" || git("show", saved.Commit+"^:doc") != "staged" || git("rev-parse", saved.Commit+"^") != saved.Staged {
		t.Fatalf("lost draft: %+v", saved)
	}
	if git("show", saved.Commit+":extra") != "password=fixture-secret" || git("ls-tree", saved.Commit, "ignored") != "" {
		t.Fatal("incorrect tracked file set")
	}
	if real != git("ls-files", "--stage") || staged != git("-C", dir, "ls-files", "--stage") || m.Config.BaseBranch != git("rev-parse", "HEAD") || git("-C", dir, "rev-parse", "HEAD") != m.Config.BaseBranch {
		t.Fatal("changed an original index or branch")
	}
	if _, err := m.RecoverDraft(ctx, repo, "feat-1", 1, false, fresh.Key); err == nil {
		t.Fatal("overwrote a recovery branch")
	}
}

func TestMissionDraftRejectsWrongCheckout(t *testing.T) {
	m, dir, git := draftFixture(t)
	repo := m.Config.RepoDir
	if err := os.WriteFile(filepath.Join(dir, "draft"), []byte("draft"), 0o600); err != nil {
		t.Fatal(err)
	}
	reject := func(cwd string) {
		t.Helper()
		if _, err := m.RecoverDraft(t.Context(), cwd, "feat-1", 0, false, ""); err == nil {
			t.Fatal("accepted unsafe checkout")
		}
	}
	reject(t.TempDir())
	m.Open = true
	reject(repo)
	m.Open = false
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.RecoverDraft(ctx, repo, "feat-1", 0, false, ""); err == nil {
		t.Fatal("accepted cancellation")
	}
	git("-C", dir, "switch", "-c", "other")
	reject(repo)
}

func TestMissionDraftRefusesNestedRepository(t *testing.T) {
	m, dir, git := draftFixture(t)
	other := filepath.Join(dir, "nested")
	git("init", other)
	git("-C", other, "-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial")
	if _, err := m.RecoverDraft(t.Context(), m.Config.RepoDir, "feat-1", 1, false, ""); err == nil || !strings.Contains(err.Error(), "nested Git") {
		t.Fatalf("nested repository: %v", err)
	}
}

func TestMissionDraftHonorsRefusalByReferenceHook(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX hook fixture")
	}
	m, dir, git := draftFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "draft"), []byte("draft"), 0o600); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(m.Config.RepoDir, ".git", "hooks", "reference-transaction")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	preview, err := m.RecoverDraft(t.Context(), m.Config.RepoDir, "feat-1", 1, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.RecoverDraft(t.Context(), m.Config.RepoDir, "feat-1", 1, false, preview.Key); err == nil {
		t.Fatal("ignored hook refusal")
	}
	history, err := m.RecoveryHistory()
	if err != nil || history != "" || git("branch", "--list", "reflect-recovery/*") != "" {
		t.Fatalf("recorded rejected branch: %s %v", history, err)
	}
}

func TestMissionDraftRetainsStagedOnlyContentEvenIfNetDiffIsEmpty(t *testing.T) {
	m, dir, git := draftFixture(t)
	repo := m.Config.RepoDir
	name := filepath.Join(dir, "draft")
	if err := os.WriteFile(name, []byte("one version\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("-C", dir, "add", "draft")
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	preview, err := m.RecoverDraft(t.Context(), repo, "feat-1", 1, false, "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.RecoverDraft(t.Context(), repo, "feat-1", 1, false, preview.Key)
	if err != nil {
		t.Fatal(err)
	}
	git("branch", "-f", d.Branch, d.Base)
	delta, err := m.RecoveryDiff(t.Context(), repo, d.Commit, false)
	if err != nil || !strings.Contains(delta, "+one version") || !strings.Contains(delta, "-one version") {
		t.Fatalf("lost intermediate content: %s %v", delta, err)
	}
	if _, err := m.RecoveryTarget(t.TempDir(), d.Commit); err == nil {
		t.Fatal("accepted another project")
	}
	if _, err := m.RecoveryTarget(repo, "../mission"); err == nil {
		t.Fatal("accepted a path")
	}
}

func TestMissionDraftRefusesFilesHiddenByIndexFlags(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			m, dir, git := draftFixture(t)
			path := filepath.Join(dir, "doc")
			if err := os.WriteFile(path, []byte("staged\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			git("-C", dir, "add", "doc")
			git("-C", dir, "update-index", flag, "doc")
			if err := os.WriteFile(path, []byte("hidden edit\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := git("-C", dir, "ls-files", "-v")
			if _, err := m.RecoverDraft(t.Context(), m.Config.RepoDir, "feat-1", 1, false, ""); err == nil || !strings.Contains(err.Error(), "index flags") {
				t.Fatalf("expected refusal for hidden edits, got %v", err)
			}
			if before != git("-C", dir, "ls-files", "-v") || git("-C", dir, "show", ":doc") != "staged" {
				t.Fatal("changed the original index")
			}
		})
	}
}
