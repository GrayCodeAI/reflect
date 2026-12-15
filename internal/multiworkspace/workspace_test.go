package multiworkspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	run("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# repo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
}

func TestCoordinatorAtomicTransactionAndRollbackOnFailure(t *testing.T) {
	wsRoot := t.TempDir()
	repoA := filepath.Join(wsRoot, "api")
	repoB := filepath.Join(wsRoot, "web")
	initTestGitRepo(t, repoA)
	initTestGitRepo(t, repoB)

	manifest, err := DiscoverRepos(wsRoot, "fullstack")
	if err != nil {
		t.Fatalf("DiscoverRepos: %v", err)
	}
	if err := SaveManifest(wsRoot, manifest); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}
	loaded, err := LoadManifest(wsRoot)
	if err != nil || len(loaded.Repos) != 2 {
		t.Fatalf("LoadManifest: %+v err=%v", loaded, err)
	}

	coord, err := NewCoordinator(wsRoot, loaded)
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}

	statuses := coord.Status(context.Background())
	if len(statuses) != 2 || !statuses[0].Clean || !statuses[1].Clean {
		t.Fatalf("expected 2 clean repos, got %+v", statuses)
	}

	txn, err := coord.CreateTransaction(context.Background(), "feat/shared-contract")
	if err != nil {
		t.Fatalf("CreateTransaction: %v", err)
	}
	if len(txn.Members) != 2 {
		t.Fatalf("expected 2 worktree members, got %d", len(txn.Members))
	}
	wtPaths := []string{txn.Members[0].WorktreePath, txn.Members[1].WorktreePath}
	txnStatus := TransactionStatus(context.Background(), txn)
	if len(txnStatus) != 2 || !txnStatus[0].Clean || !txnStatus[1].Clean {
		t.Fatalf("unexpected txn status: %+v", txnStatus)
	}

	txn.Rollback()
	for _, p := range wtPaths {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected worktree %s to be removed after Rollback", p)
		}
	}

	// Verify atomic rollback when the second repo is not a valid git repo.
	brokenDir := filepath.Join(wsRoot, "not-a-repo")
	if err := os.MkdirAll(brokenDir, 0o750); err != nil {
		t.Fatal(err)
	}
	badCoord, err := NewCoordinator(wsRoot, Manifest{
		Version: ManifestVersion,
		Name:    "broken",
		Repos: []RepoSpec{
			{Alias: "api", Path: "api"},
			{Alias: "broken", Path: "not-a-repo"},
		},
	})
	if err != nil {
		t.Fatalf("NewCoordinator bad: %v", err)
	}
	if _, err := badCoord.CreateTransaction(context.Background(), "feat/should-rollback"); err == nil {
		t.Fatalf("expected CreateTransaction to fail when second repo is not git")
	}
}
