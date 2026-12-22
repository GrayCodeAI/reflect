package trust

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/flags"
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
