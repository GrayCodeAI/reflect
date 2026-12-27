package gitworktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCreateWorktree(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	run("git", "init")
	run("git", "config", "user.email", "test@example.com")
	run("git", "config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("git", "add", ".")
	run("git", "commit", "-m", "init")

	path, cleanup, err := Create(context.Background(), dir, "test-branch")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := os.Stat(filepath.Join(path, "f.txt")); err != nil {
		t.Fatalf("worktree missing file: %v", err)
	}
}

func TestCreatePreservesRetainedWorktree(t *testing.T) {
	repo := initTestRepo(t)
	path, _, err := Create(t.Context(), repo, "feature/child")
	if err != nil {
		t.Fatal(err)
	}
	draft := filepath.Join(path, "shared.txt")
	if err := os.WriteFile(draft, []byte("uncommitted draft"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, branch := range []string{"feature/child", "feature-child", ".", "/", "/child", "child/"} {
		if _, _, cleanup, err := CreateWithBranch(t.Context(), repo, branch); err == nil || cleanup != nil {
			t.Fatalf("accepted branch %q", branch)
		}
		if data, err := os.ReadFile(draft); err != nil || string(data) != "uncommitted draft" {
			t.Fatalf("creating %q changed the retained draft: %q, %v", branch, data, err)
		}
	}
	if got := runManageGit(t, path, "branch", "--show-current"); got != "feature/child" {
		t.Fatalf("retained branch = %q", got)
	}
	if got := runManageGit(t, repo, "branch", "--list", "feature-child"); got != "" {
		t.Fatalf("collision created another branch: %s", got)
	}
}

func TestCreateRequiresUnusedDestination(t *testing.T) {
	repo := initTestRepo(t)
	base := filepath.Join(repo, ".reflect", "worktrees")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"file", "directory", "symlink", "dangling"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(base, kind)
			switch kind {
			case "file":
				if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				target := t.TempDir()
				if kind == "dangling" {
					target = filepath.Join(target, "absent")
				}
				if err := os.Symlink(target, path); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := Create(t.Context(), repo, kind); err == nil {
				t.Fatalf("accepted existing %s", kind)
			}
			if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) {
				t.Fatalf("existing %s was removed or replaced: %v", kind, err)
			}
		})
	}
}

func TestCreateRefusesSymlinkedWorktreeParents(t *testing.T) {
	for _, part := range []string{".reflect", filepath.Join(".reflect", "worktrees")} {
		repo := initTestRepo(t)
		outside := t.TempDir()
		link := filepath.Join(repo, part)
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, _, err := Create(t.Context(), repo, "candidate"); err == nil {
			t.Fatalf("followed %s", part)
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
			t.Fatalf("wrote through %s: %v %v", part, entries, err)
		}
	}
}

func TestCreateExistingBranchReleasesOnlyReservation(t *testing.T) {
	repo := initTestRepo(t)
	runManageGit(t, repo, "branch", "existing")
	if _, _, err := Create(t.Context(), repo, "existing"); err == nil {
		t.Fatal("unexpectedly reused existing branch")
	}
	if _, err := os.Lstat(filepath.Join(repo, ".reflect", "worktrees", "existing")); !os.IsNotExist(err) {
		t.Fatalf("left a reservation after git refused to add: %v", err)
	}
	runManageGit(t, repo, "rev-parse", "--verify", "refs/heads/existing")
}

func TestCleanupPreservesChangedWorktrees(t *testing.T) {
	for _, kind := range []string{"dirty", "locked", "replaced", "switched"} {
		t.Run(kind, func(t *testing.T) {
			repo := initTestRepo(t)
			path, cleanup, err := Create(t.Context(), repo, "candidate")
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "dirty":
				if err := os.WriteFile(filepath.Join(path, "shared.txt"), []byte("my draft"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "locked":
				runManageGit(t, repo, "worktree", "lock", path)
			case "replaced":
				if err := os.Rename(path, path+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "shared.txt"), []byte("unrelated data"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "switched":
				runManageGit(t, path, "checkout", "-b", "replacement")
			}
			file := filepath.Join(path, "shared.txt")
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			cleanup()
			if after, err := os.ReadFile(file); err != nil || string(after) != string(before) {
				t.Fatalf("cleanup changed the checkout: %q, %v", after, err)
			}
			runManageGit(t, repo, "rev-parse", "--verify", "refs/heads/candidate")
		})
	}
}

func TestCleanupDropsCleanCandidateOnlyOnce(t *testing.T) {
	repo := initTestRepo(t)
	path, cleanup, err := Create(t.Context(), repo, "candidate")
	if err != nil {
		t.Fatal(err)
	}
	runManageGit(t, path, "commit", "--allow-empty", "-m", "discarded candidate")
	cleanup()
	if got := runManageGit(t, repo, "branch", "--list", "candidate"); got != "" {
		t.Fatalf("obsolete clean branch remains: %s", got)
	}
	again, cleanupAgain, err := Create(t.Context(), repo, "candidate")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupAgain()
	cleanup()
	if _, err := os.Stat(filepath.Join(again, "shared.txt")); err != nil {
		t.Fatalf("old cleanup removed a new checkout: %v", err)
	}
}

func TestCleanupDoesNotRemoveReplacementCheckoutOfSameBranch(t *testing.T) {
	repo := initTestRepo(t)
	path, cleanup, err := Create(t.Context(), repo, "candidate")
	if err != nil {
		t.Fatal(err)
	}
	// A later checkout can have the same path, branch and commit. Neither
	// its clean status nor the matching name makes the old cleanup valid.
	runManageGit(t, repo, "worktree", "remove", path)
	runManageGit(t, repo, "worktree", "add", path, "candidate")
	cleanup()
	if _, err := os.Stat(filepath.Join(path, "shared.txt")); err != nil {
		t.Fatalf("old cleanup removed a replacement checkout: %v", err)
	}
}
