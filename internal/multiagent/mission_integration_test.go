package mission

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func reviewRepo(t *testing.T) (string, func(...string) string) {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	git("commit", "--allow-empty", "-m", "base")
	return repo, git
}

func TestMissionCombinesWaveBeforeReleasingDependents(t *testing.T) {
	for _, outcome := range []string{"pass", "fail", "cancel", "existing branch", "unrelated commit"} {
		t.Run(outcome, func(t *testing.T) {
			dir, git := reviewRepo(t)
			base := git("rev-parse", "HEAD")
			tree := git("rev-parse", "HEAD^{tree}")
			left := git("commit-tree", tree, "-p", base, "-m", "left")
			right := git("commit-tree", tree, "-p", base, "-m", "right")
			if outcome == "unrelated commit" {
				right = git("commit-tree", tree, "-m", "other root")
			}
			m := New("review waves", Config{RepoDir: dir, BaseBranch: base, EnableVerifyPhase: true})
			m.Dir = t.TempDir()
			m.Features = append(testFeatures(), Feature{ID: "child", Status: FeaturePending})
			ref := "reflect-review/" + m.ID + "/wave-1"
			if outcome == "existing branch" {
				git("branch", ref, base)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var checked, received string
			worker := func(_ context.Context, f *Feature, _ string, cfg Config) (*Handoff, error) {
				switch f.ID {
				case "feat-1":
					return &Handoff{CommitID: left}, nil
				case "feat-2":
					return &Handoff{CommitID: right}, nil
				default:
					received = cfg.BaseBranch
					return &Handoff{CommitID: received}, nil
				}
			}
			verify := func(_ context.Context, f *Feature, h *Handoff) (bool, string, error) {
				if f.ID == "combined" {
					checked = h.CommitID
					if outcome == "cancel" {
						cancel()
					}
					if outcome == "fail" {
						return false, "broken password=fixture-value", nil
					}
				}
				return true, "pass", nil
			}
			err := m.RunStaged(ctx, worker, WithVerify(verify), WithCombinedVerification(), WithExecutionWaves([][]string{{"feat-1", "feat-2"}, {"child"}}))
			saved, loadErr := LoadMission(m.Dir)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if git("rev-parse", "HEAD") != base || saved.Config.BaseBranch != base {
				t.Fatal("starting point moved")
			}
			if outcome == "pass" {
				if err != nil || checked == "" || received != checked || git("rev-parse", ref) != checked || saved.Status != StatusCompleted || len(saved.Reviews) != 2 {
					t.Fatalf("received=%q checked=%q saved=%+v err=%v", received, checked, saved.Reviews, err)
				}
				return
			}
			if err == nil || received != "" || saved.Status != StatusFailed || len(saved.WaveJoins) != 1 || len(saved.WaveJoins[0].BlockedIDs) != 1 || portableWaveStatus(saved.WaveJoins[0]) != "failed" {
				t.Fatalf("err=%v child=%s status=%s joins=%+v", err, received, saved.Status, saved.WaveJoins)
			}
			if outcome == "cancel" && (!errors.Is(err, context.Canceled) || saved.Reviews[0].Status != "interrupted" || git("rev-parse", ref) != checked) {
				t.Fatalf("lost canceled result: %+v", saved.Reviews)
			}
			if outcome == "existing branch" && git("rev-parse", ref) != base {
				t.Fatal("overwrote existing branch")
			}
			if outcome == "unrelated commit" && checked != "" {
				t.Fatal("checked unrelated history")
			}
			if strings.Contains(saved.LineageMarkdown(), "fixture-value") {
				t.Fatal("leaked check output")
			}
		})
	}
}

func TestReviewDiffRequiresOriginalDirectoryAndPinnedIDs(t *testing.T) {
	dir, git := reviewRepo(t)
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "example"), []byte("password=fixture-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "example")
	git("commit", "-m", "edit")
	tip := git("rev-parse", "HEAD")
	m := New("test", Config{RepoDir: dir, BaseBranch: base})
	m.Reviews = []Review{{CommitID: tip, Status: "failed"}}
	ctx := context.Background()
	if _, err := m.ReviewDiff(ctx, t.TempDir(), "", 0, false); err == nil {
		t.Fatal("accepted another workspace")
	}
	diff, err := m.ReviewDiff(ctx, dir, "", 0, false)
	if err != nil || strings.Contains(diff, "fixture-value") || !strings.Contains(diff, "[REDACTED") {
		t.Fatalf("diff=%q err=%v", diff, err)
	}
	for _, bad := range []string{"--output=bad", "main", "HEAD", ""} {
		m.Reviews[0].CommitID = bad
		if _, err := m.ReviewDiff(ctx, dir, "", 0, false); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
