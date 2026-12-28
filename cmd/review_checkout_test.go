package cmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	reviewcontracts "github.com/GrayCodeAI/reflect/internal/contracts/review"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestReviewCheckoutIsolatesAndVerifiesCommits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	root := t.TempDir()
	tmp := t.TempDir()
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, tmp)
	}
	storage.SetTestDirs(t, t.TempDir())
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := workGit(dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write := func(dir, filename, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, filename), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(root, "init", "-b", "main")
	git(root, "config", "user.name", "Review Test")
	git(root, "config", "user.email", "fixture@example.invalid")
	git(root, "config", "commit.gpgsign", "false")
	git(root, "config", "core.hooksPath", filepath.Join(root, ".no-hooks"))
	write(root, "source", "original")
	git(root, "add", "source")
	git(root, "commit", "-m", "initial")
	base := git(root, "rev-parse", "HEAD")
	write(root, "source", "staged")
	git(root, "add", "source")
	write(root, "source", "unsaved edit")
	write(root, "notes", "local notes")

	s := reviewTestStore(t, root)
	id, err := s.Start(base)
	if err != nil {
		t.Fatal(err)
	}
	findings := []reviewcontracts.Finding{{File: "source", Message: "fix this"}}
	if err := s.Update(id, ReviewStatusOpen, &reviewcontracts.Result{Findings: findings}); err != nil {
		t.Fatal(err)
	}

	co, err := openReviewCheckout(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if co.dir == root || co.branch == "" {
		t.Fatalf("worktree was not isolated: %+v", co)
	}
	assertOpen := func() {
		t.Helper()
		rec, err := s.Get(id)
		if err != nil || rec.Status != ReviewStatusOpen {
			t.Fatalf("expected open review: %v, %v", rec, err)
		}
	}
	for _, run := range []func(*ReviewRecord) error{
		func(*ReviewRecord) error { return context.Canceled },
		func(*ReviewRecord) error { return nil },
		func(*ReviewRecord) error {
			git(co.dir, "commit", "--allow-empty", "-m", "empty")
			return nil
		},
	} {
		if commits, err := co.apply(s, id, run); err == nil || len(commits) != 0 {
			t.Fatalf("no changes accepted: %v, %v", commits, err)
		}
		assertOpen()
	}

	var expected []string
	commits, err := co.apply(s, id, func(r *ReviewRecord) error {
		for _, text := range []string{"first fix", "second fix"} {
			write(co.dir, "source", text)
			git(co.dir, "commit", "-am", text)
			expected = append(expected, git(co.dir, "rev-parse", "HEAD"))
		}
		return nil
	})
	if err != nil || len(commits) != 2 || commits[0] != expected[0] || commits[1] != expected[1] {
		t.Fatalf("wrong commits: %v, %v", commits, err)
	}
	rec, err := s.Get(id)
	if err != nil || rec.Status != ReviewStatusFixed {
		t.Fatalf("expected fixed review: %v, %v", rec, err)
	}
	_, err = co.apply(s, id, func(*ReviewRecord) error {
		t.Fatal("another fix started after the review changed status")
		return nil
	})
	if err == nil {
		t.Fatal("stale review accepted")
	}
	co.close()
	if _, err := os.Stat(co.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("clean linked checkout was not retired")
	}
	if got := git(root, "rev-parse", co.branch); got != commits[1] {
		t.Fatalf("fix branch moved to %q", got)
	}
	if git(root, "rev-parse", "HEAD") != base || git(root, "show", ":source") != "staged" {
		t.Fatal("the source HEAD or index changed")
	}
	for file, want := range map[string]string{"source": "unsaved edit", "notes": "local notes"} {
		got, err := os.ReadFile(filepath.Join(root, file))
		if err != nil || string(got) != want {
			t.Fatalf("source checkout changed: %s = %q, %v", file, got, err)
		}
	}

	dirty, err := openReviewCheckout(root, true)
	if err != nil {
		t.Fatal(err)
	}
	write(dirty.dir, "unfinished", "retain")
	dirty.close()
	got, err := os.ReadFile(filepath.Join(dirty.dir, "unfinished"))
	if err != nil || string(got) != "retain" {
		t.Fatalf("uncommitted work lost: %q, %v", got, err)
	}
}

func TestAwaitReviewRequiresCompletionOfTheRequestedCommit(t *testing.T) {
	dir := t.TempDir()
	storage.SetTestDirs(t, dir)
	s := reviewTestStore(t, dir)
	sha := strings.Repeat("b", 40)
	id, err := s.Start(sha)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := awaitReview(ctx, s, sha, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled wait: %v", err)
	}
	if _, err := awaitReview(t.Context(), s, sha, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
	if err := s.SetStatus(id, ReviewStatusFailed); err != nil {
		t.Fatal(err)
	}
	if _, err := awaitReview(t.Context(), s, sha, time.Second); err == nil {
		t.Fatal("failed review treated as complete")
	}
	retry, err := s.Start(sha)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(retry, ReviewStatusPassed); err != nil {
		t.Fatal(err)
	}
	got, err := awaitReview(t.Context(), s, sha, time.Second)
	if err != nil || got.ID != retry || got.Status != ReviewStatusPassed {
		t.Fatalf("expected completed retry: %+v, %v", got, err)
	}
}
