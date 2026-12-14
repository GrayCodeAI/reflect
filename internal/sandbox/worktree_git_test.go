package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestResolveLinkedWorktree_AndSandboxMount(t *testing.T) {
	base := t.TempDir()
	mainRepo := filepath.Join(base, "main")
	wtDir := filepath.Join(base, "wt-feature")

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	_ = os.MkdirAll(mainRepo, 0o755)
	runGit(mainRepo, "init")
	runGit(mainRepo, "config", "user.email", "test@example.com")
	runGit(mainRepo, "config", "user.name", "Tester")
	_ = os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hi\n"), 0o644)
	runGit(mainRepo, "add", "README.md")
	runGit(mainRepo, "commit", "-m", "init")
	runGit(mainRepo, "worktree", "add", "-b", "feat/wt", wtDir)

	// Main repo is NOT a linked worktree
	if _, ok := ResolveLinkedWorktree(mainRepo); ok {
		t.Fatal("main repo should not resolve as linked worktree")
	}

	// Linked worktree resolves common .git dir bidirectionally
	lw, ok := ResolveLinkedWorktree(wtDir)
	if !ok || !strings.HasSuffix(lw.Common, ".git") {
		t.Fatalf("expected valid linked worktree, got ok=%v lw=%+v", ok, lw)
	}

	// bwrap and seatbelt both grant RW access to lw.Common under workspace-write
	bargs, err := bwrapArgs(Config{Mode: ModeBwrap, Preset: PresetWorkspaceWrite}, wtDir, "git status")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(bargs, lw.Common) {
		t.Fatalf("bwrapArgs missing common git dir %s: %v", lw.Common, bargs)
	}

	sb, err := seatbeltProfile(Config{Mode: ModeSeatbelt, Preset: PresetWorkspaceWrite}, wtDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sb, lw.Common) {
		t.Fatalf("seatbeltProfile missing common git dir %s: %s", lw.Common, sb)
	}
}
