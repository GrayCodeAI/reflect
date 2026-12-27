package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildChildRepoMapSection(t *testing.T) {
	t.Parallel()
	empty := t.TempDir()
	if got := buildChildRepoMapSection(empty, nil); got != "" {
		t.Fatalf("expected empty repo map for empty dir, got %q", got)
	}
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nfunc ComputeAnswer() int { return 42 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := buildChildRepoMapSection(repo, []string{"main.go"})
	if !strings.Contains(got, "<repo-map>") || !strings.Contains(got, "ComputeAnswer") {
		t.Fatalf("expected ranked symbol inside <repo-map>, got %q", got)
	}
}

func TestRunBestOfN_SelectsSmallestVerifiedPatchAndMerges(t *testing.T) {
	storageDir := t.TempDir()
	_ = storageDir
	repo := initTempGitRepo(t)

	cfg := BestOfNConfig{
		RepoDir:     repo,
		Prompt:      "fix target.txt",
		N:           3,
		ApplyWinner: true,
		CandidateRunner: func(_ context.Context, idx int, wt string) (string, error) {
			switch idx {
			case 0:
				// Fails verification
				return "bad patch", os.WriteFile(filepath.Join(wt, "broken.txt"), []byte("bad\n"), 0o600)
			case 1:
				// Verified, modifies 2 files
				_ = os.WriteFile(filepath.Join(wt, "winner_a.txt"), []byte("a\n"), 0o600)
				return "two files", os.WriteFile(filepath.Join(wt, "winner_b.txt"), []byte("b\n"), 0o600)
			default:
				// Verified, modifies only 1 file -> should win smallest-diff tie-breaker
				return "minimal", os.WriteFile(filepath.Join(wt, "minimal.txt"), []byte("clean\n"), 0o600)
			}
		},
		VerifyFn: func(_ context.Context, wt string) (bool, string, error) {
			if _, err := os.Stat(filepath.Join(wt, "broken.txt")); err == nil {
				return false, "broken.txt failed", nil
			}
			return true, "ok", nil
		},
	}

	res, err := RunBestOfN(t.Context(), nil, cfg)
	if err != nil {
		t.Fatalf("RunBestOfN failed: %v", err)
	}
	if !res.HasWinner || res.WinnerIdx != 2 || !res.Applied {
		t.Fatalf("expected candidate 2 to win and apply, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(repo, "minimal.txt")); err != nil {
		t.Fatalf("winning file minimal.txt not merged into repo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "winner_a.txt")); err == nil {
		t.Fatal("non-winning candidate file leaked into repo")
	}
}

func TestBestOfNRetainsWinnerWhenApplyFails(t *testing.T) {
	for _, failure := range []string{"merge hook", "new edits", "different branch"} {
		t.Run(failure, func(t *testing.T) {
			repo := initTempGitRepo(t)
			if failure == "merge hook" {
				hook := filepath.Join(repo, ".git", "hooks", "pre-merge-commit")
				if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			res, err := RunBestOfN(t.Context(), nil, BestOfNConfig{
				RepoDir: repo, N: 1, ApplyWinner: true,
				CandidateRunner: func(ctx context.Context, _ int, wt string) (string, error) {
					switch failure {
					case "new edits":
						if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("manual"), 0o600); err != nil {
							return "", err
						}
					case "different branch":
						if _, err := gitCmdOutput(ctx, repo, "checkout", "-b", "another"); err != nil {
							return "", err
						}
					}
					return "", os.WriteFile(filepath.Join(wt, "proof"), []byte("verified"), 0o600)
				},
				VerifyFn: func(context.Context, string) (bool, string, error) { return true, "ok", nil },
			})
			if err == nil || !res.HasWinner || res.Applied {
				t.Fatalf("wanted a retained, unapplied winner, got %+v, %v", res, err)
			}
			w := res.Candidates[res.WinnerIdx]
			contents, readErr := os.ReadFile(filepath.Join(w.WorktreePath, "proof"))
			if readErr != nil || string(contents) != "verified" || !strings.Contains(err.Error(), w.WorktreePath) {
				t.Fatalf("expected recoverable winner with path in error, got %v, %q, %v", err, contents, readErr)
			}
			if _, e := gitCmdOutput(t.Context(), repo, "rev-parse", "--verify", w.Branch); e != nil {
				t.Fatal(e)
			}
			if _, e := os.Stat(filepath.Join(repo, "proof")); !os.IsNotExist(e) {
				t.Fatalf("unapplied change leaked into project %v", e)
			}
			if failure == "new edits" {
				if b, _ := os.ReadFile(filepath.Join(repo, "README.md")); string(b) != "manual" {
					t.Fatal("manual edit was overwritten")
				}
			}
		})
	}
}

func TestBestOfNCancellationPreservesUncommittedWork(t *testing.T) {
	repo := initTempGitRepo(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	res, err := RunBestOfN(ctx, nil, BestOfNConfig{
		RepoDir: repo, N: 1, ApplyWinner: true,
		CandidateRunner: func(_ context.Context, _ int, wt string) (string, error) {
			if err := os.WriteFile(filepath.Join(wt, "draft"), []byte("in progress"), 0o600); err != nil {
				return "", err
			}
			cancel()
			return "", ctx.Err()
		},
	})
	if !errors.Is(err, context.Canceled) || res.HasWinner || res.Applied {
		t.Fatalf("wanted cancellation, got %+v, %v", res, err)
	}
	c := res.Candidates[0]
	draft, readErr := os.ReadFile(filepath.Join(c.WorktreePath, "draft"))
	if readErr != nil || string(draft) != "in progress" || !strings.Contains(err.Error(), c.WorktreePath) {
		t.Fatalf("expected saved draft location in %v, got %q, %v", err, draft, readErr)
	}
}
