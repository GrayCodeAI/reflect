package mission

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Simulate the filesystem left when Git has committed the branch but the
// process has not yet renamed the journal. The CLI fixture kills a real host.
func pendingFixture(t *testing.T, staged, working bool) (*Mission, Draft, func(...string) string) {
	t.Helper()
	m, dir, git := draftFixture(t)
	path := filepath.Join(dir, "draft")
	if staged {
		if err := os.WriteFile(path, []byte("staged\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git("-C", dir, "add", "draft")
	}
	if working {
		if err := os.WriteFile(path, []byte("working\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	repo := m.Config.RepoDir
	preview, err := m.RecoverDraft(t.Context(), repo, "feat-1", 0, false, "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.RecoverDraft(t.Context(), repo, "feat-1", 0, false, preview.Key)
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(m.draftDir(), d.Commit)
	if err := os.Rename(record+".json", record+".pending"); err != nil {
		t.Fatal(err)
	}
	return m, d, git
}

func TestMissionDraftConfirmWithoutWorker(t *testing.T) {
	for _, tt := range []struct {
		name            string
		staged, working bool
	}{{"staged", true, false}, {"working", false, true}, {"both", true, true}} {
		t.Run(tt.name, func(t *testing.T) {
			m, d, git := pendingFixture(t, tt.staged, tt.working)
			cwd := m.Config.RepoDir
			git("worktree", "remove", "--force", m.Features[0].Attempts[0].RepoPath)
			git("pack-refs", "--all")
			before := git("show-ref")
			history, err := m.RecoveryHistory()
			if err != nil || !strings.Contains(history, "--finish "+d.Commit) || strings.Contains(history, "## Recovered drafts") {
				t.Fatalf("pending history: %s %v", history, err)
			}
			if _, err := m.RecoveryTarget(cwd, d.Commit); err == nil {
				t.Fatal("permitted a pending recheck")
			}
			got, err := m.FinishDraft(t.Context(), cwd, d.Commit)
			if err != nil || got.Commit != d.Commit || got.Staged != d.Staged || before != git("show-ref") {
				t.Fatalf("confirmation: %+v %v", got, err)
			}
			if _, err = m.FinishDraft(t.Context(), cwd, d.Commit); err == nil {
				t.Fatal("confirmed an already completed report")
			}
			if _, err = m.RecoveryTarget(cwd, d.Commit); err != nil {
				t.Fatal(err)
			}
			history, err = m.RecoveryHistory()
			if err != nil || strings.Contains(history, "--finish") || strings.Count(history, d.Commit) != 1 {
				t.Fatalf("final history: %s %v", history, err)
			}
		})
	}
}

func TestMissionDraftConfirmRejectsUnprovenSave(t *testing.T) {
	m, d, git := pendingFixture(t, true, true)
	repo := m.Config.RepoDir
	pending := filepath.Join(m.draftDir(), d.Commit+".pending")
	reject := func(ctx context.Context, cwd, id string) {
		t.Helper()
		if _, err := m.FinishDraft(ctx, cwd, id); err == nil {
			t.Fatal("accepted an unproven save")
		}
		if _, err := os.Stat(pending); err != nil {
			t.Fatal("lost pending evidence", err)
		}
		if _, err := m.RecoveryTarget(repo, d.Commit); err == nil {
			t.Fatal("made an unconfirmed save eligible for checks")
		}
	}
	ctx := t.Context()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	reject(cancelled, repo, d.Commit)
	reject(ctx, t.TempDir(), d.Commit)
	reject(ctx, repo, "../escape")
	reject(ctx, repo, d.Base)
	m.Open = true
	reject(ctx, repo, d.Commit)
	m.Open = false
	t.Run("redirected git", func(t *testing.T) {
		t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
		reject(ctx, repo, d.Commit)
	})
	raw, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Draft){
		func(d *Draft) { d.Staged = "" },
		func(d *Draft) { d.Branch = "reflect-recovery/" + m.ID + "/ffffffffffffffff" },
		func(d *Draft) { d.Feature = "other" },
		func(d *Draft) { d.Attempt = 0 },
		func(d *Draft) { d.Base = d.Commit },
		func(d *Draft) { d.Commit = d.Staged },
	} {
		bad := d
		change(&bad)
		b, err := json.Marshal(bad)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pending, b, 0o600); err != nil {
			t.Fatal(err)
		}
		reject(ctx, repo, d.Commit)
	}
	if err := os.WriteFile(pending, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	git("branch", "-D", d.Branch)
	reject(ctx, repo, d.Commit)
	git("branch", "same-commit", d.Commit)
	git("symbolic-ref", "refs/heads/"+d.Branch, "refs/heads/same-commit")
	reject(ctx, repo, d.Commit)
}

func TestMissionDraftProtectsDanglingSymbolicRef(t *testing.T) {
	m, dir, git := draftFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "draft"), []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := m.Config.RepoDir
	preview, err := m.RecoverDraft(t.Context(), cwd, "feat-1", 1, false, "")
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/heads/reflect-recovery/" + m.ID + "/" + preview.Key[:16]
	git("symbolic-ref", ref, "refs/heads/missing")
	before := git("count-objects")
	if _, err := m.RecoverDraft(t.Context(), cwd, "feat-1", 1, false, preview.Key); err == nil {
		t.Fatal("replaced symbolic ref")
	}
	if git("symbolic-ref", ref) != "refs/heads/missing" || git("count-objects") != before {
		t.Fatal("changed references or objects")
	}
}

func TestMissionDraftDamagedRecordDoesNotHideOtherSaves(t *testing.T) {
	m, d, _ := pendingFixture(t, true, false)
	repo := m.Config.RepoDir
	broken := filepath.Join(m.draftDir(), d.Commit+".json")
	if err := os.WriteFile(broken, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.FinishDraft(t.Context(), repo, d.Commit); err == nil {
		t.Fatal("replaced existing evidence")
	}
	raw, err := os.ReadFile(broken)
	if err != nil || string(raw) != "partial" {
		t.Fatal("overwrote report", err)
	}
	history, err := m.RecoveryHistory()
	if err != nil || !strings.Contains(history, "Unreadable recovery record") || !strings.Contains(history, "--finish "+d.Commit) {
		t.Fatalf("history: %s %v", history, err)
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RecoveryTarget(repo, d.Commit); err == nil || !strings.Contains(err.Error(), "--finish "+d.Commit) {
		t.Fatalf("no actionable guidance: %v", err)
	}
	if _, err := m.FinishDraft(t.Context(), repo, d.Commit); err != nil {
		t.Fatal(err)
	}
}
