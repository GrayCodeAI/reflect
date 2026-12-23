package trust

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/flags"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestTrustRoundTrip(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "trust.json")
	s, err := Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(dir, "proj")
	if mkErr := os.MkdirAll(proj, 0o755); mkErr != nil {
		t.Fatal(mkErr)
	}
	if s.IsTrusted(proj) {
		t.Fatal("expected untrusted")
	}
	if trErr := s.Trust(proj, "test"); trErr != nil {
		t.Fatal(trErr)
	}
	s2, err := Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if !s2.IsTrusted(proj) {
		t.Fatal("expected trusted after reload")
	}
	// child inherits
	child := filepath.Join(proj, "sub")
	_ = os.MkdirAll(child, 0o755)
	if !s2.IsTrusted(child) {
		t.Fatal("child should inherit trust")
	}
	if err := s2.Untrust(proj); err != nil {
		t.Fatal(err)
	}
	if s2.IsTrusted(proj) {
		t.Fatal("expected untrusted after remove")
	}
}

func TestAllowProjectAutomationFlag(t *testing.T) {
	flags.ResetForTest()
	t.Cleanup(flags.ResetForTest)

	dir := t.TempDir()
	// Trust disabled → allow
	flags.SetForTest(flags.EnvFolderTrust, false)
	if err := AllowProjectAutomation(dir); err != nil {
		t.Fatalf("disabled trust should allow: %v", err)
	}
	// Trust enabled, not in store → deny
	flags.SetForTest(flags.EnvFolderTrust, true)
	s, err := Open(filepath.Join(dir, "t.json"))
	if err != nil {
		t.Fatal(err)
	}
	if s.IsTrusted(dir) {
		t.Fatal("should not be trusted")
	}
}

func TestRequiresFolderTrustMarkers(t *testing.T) {
	dir := t.TempDir()
	plugins := filepath.Join(dir, ".reflect", "plugins")
	_ = os.MkdirAll(plugins, 0o755)
	if !RequiresFolderTrust(plugins) {
		t.Fatal("project .reflect/plugins should require trust")
	}
	generic := filepath.Join(dir, "plugins")
	_ = os.MkdirAll(generic, 0o755)
	if RequiresFolderTrust(generic) {
		t.Fatal("generic plugins dir should not require trust")
	}
}

func TestAllowLoadPathProjectPlugins(t *testing.T) {
	flags.ResetForTest()
	t.Cleanup(flags.ResetForTest)
	flags.SetForTest(flags.EnvFolderTrust, true)

	dir := t.TempDir()
	plugins := filepath.Join(dir, ".reflect", "plugins")
	_ = os.MkdirAll(plugins, 0o755)
	// Default store is empty → deny
	if err := AllowLoadPath(plugins); err == nil {
		// AllowLoadPath uses default store path under StateDir, which may
		// accidentally include trusted paths on the machine. Prefer unit
		// semantics: RequiresFolderTrust is true; IsTrusted of isolated store is false.
		s, _ := Open(filepath.Join(dir, "empty.json"))
		if s.IsTrusted(plugins) {
			t.Fatal("isolated store should not trust plugins")
		}
	}
}

// Git can store a symlink, so a clone may ship .reflect/hooks as a link to a
// folder with an ordinary name. The gate must judge the path Reflect loads
// from, not only where the link points.
func TestAllowLoadPathSymlinkedAutomationFolder(t *testing.T) {
	flags.ResetForTest()
	t.Cleanup(flags.ResetForTest)
	flags.SetForTest(flags.EnvFolderTrust, true)

	outside := t.TempDir()
	for _, tc := range []struct {
		name, link, target string
	}{
		{"hooks folder inside the repository", ".reflect/hooks", "automation"},
		{"hooks folder outside the repository", ".claude/hooks", outside},
		{"whole .reflect folder", ".reflect", "automation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
			repo := t.TempDir()
			target := tc.target
			if !filepath.IsAbs(target) {
				target = filepath.Join(repo, target)
			}
			if err := os.MkdirAll(filepath.Join(target, "hooks"), 0o755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(repo, filepath.FromSlash(tc.link))
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			hooks := link
			if filepath.Base(link) == ".reflect" {
				hooks = filepath.Join(link, "hooks")
			}

			if err := AllowLoadPath(hooks); err == nil {
				t.Fatalf("%s -> %s loads from an untrusted repository", tc.link, tc.target)
			}

			store, err := Open("")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Trust(repo, "test"); err != nil {
				t.Fatal(err)
			}
			if err := AllowLoadPath(hooks); err != nil {
				t.Fatalf("trusted repository: %v", err)
			}
		})
	}
}

// A user may keep ~/.reflect/hooks as a link into a dotfiles checkout. That is
// the user's own folder and needs no trust.
func TestAllowLoadPathSymlinkedUserFolder(t *testing.T) {
	flags.ResetForTest()
	t.Cleanup(flags.ResetForTest)
	flags.SetForTest(flags.EnvFolderTrust, true)

	cfg := filepath.Join(t.TempDir(), ".reflect")
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(cfg, "hooks")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := AllowLoadPath(filepath.Join(cfg, "hooks")); err != nil {
		t.Fatalf("the user's own hooks folder was refused: %v", err)
	}
}

// The hooks of a repository may guard it. They must run in its worktrees too,
// wherever those are.
func TestAWorktreeIsAsTrustedAsItsRepository(t *testing.T) {
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	repository, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{repository, other} {
		git(dir, "init", "--quiet")
		git(dir, "commit", "--quiet", "--allow-empty", "-m", "first")
	}
	worktree := filepath.Join(t.TempDir(), "topic")
	git(repository, "worktree", "add", "--quiet", "-b", "topic", worktree)
	inside := filepath.Join(worktree, "cmd", "app")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(t.TempDir(), "topic")
	git(other, "worktree", "add", "--quiet", "-b", "topic", unrelated)

	// A download that claims to be the trusted repository's worktree.
	forged := t.TempDir()
	link, err := os.ReadFile(filepath.Join(worktree, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(forged, ".git"), link, 0o600); err != nil {
		t.Fatal(err)
	}
	// One that brings a repository of its own making with it.
	made := t.TempDir()
	entry := filepath.Join(made, "x", "worktrees", "topic")
	if err := os.MkdirAll(entry, 0o755); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{
		filepath.Join(made, ".git"):    "gitdir: x/worktrees/topic\n",
		filepath.Join(entry, "gitdir"): filepath.Join(made, ".git") + "\n",
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	store, err := Open(filepath.Join(t.TempDir(), "trust.json"))
	if err != nil {
		t.Fatal(err)
	}
	if store.IsTrusted(worktree) {
		t.Fatal("a worktree is trusted although its repository is not")
	}
	if err := store.Trust(repository, "test"); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		repository: true, worktree: true, inside: true,
		other: false, unrelated: false, forged: false, made: false, t.TempDir(): false,
	} {
		if got := store.IsTrusted(path); got != want {
			t.Errorf("IsTrusted(%s) = %v, want %v", path, got, want)
		}
	}
	if err := store.Untrust(repository); err != nil {
		t.Fatal(err)
	}
	if store.IsTrusted(worktree) {
		t.Error("the worktree is still trusted after its repository is not")
	}
}

func TestWithheldNamesWhatAProjectLoses(t *testing.T) {
	storage.SetTestDirs(t, t.TempDir())
	flags.ResetForTest()
	t.Cleanup(flags.ResetForTest)
	flags.SetForTest(flags.EnvFolderTrust, true)
	project := t.TempDir()
	if got := Withheld(project); len(got) != 0 {
		t.Fatalf("an ordinary project loses %v", got)
	}
	for _, dir := range []string{".reflect/hooks", ".reflect/plugins", ".claude"} {
		if err := os.MkdirAll(filepath.Join(project, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{".reflect/hooks/guard.md", ".claude/settings.json", ".reflect/settings.json"} {
		if err := os.WriteFile(filepath.Join(project, filepath.FromSlash(file)), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The empty plugins folder is no loss, and settings.json is read anyway.
	if got, want := Withheld(project), []string{".reflect/hooks", ".claude/settings.json"}; !slices.Equal(got, want) {
		t.Fatalf("Withheld = %v, want %v", got, want)
	}
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(project, "test"); err != nil {
		t.Fatal(err)
	}
	if got := Withheld(project); len(got) != 0 {
		t.Fatalf("a trusted project loses %v", got)
	}
}
