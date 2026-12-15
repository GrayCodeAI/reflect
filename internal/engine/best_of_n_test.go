package engine

import (
	"context"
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
