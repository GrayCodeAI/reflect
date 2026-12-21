package prompttemplates

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

func TestDiscoverAndExpand(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	root := filepath.Join(cfg, "prompts")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: review\nDescription: Review $1\n---\nReview $1 in detail. Extra: $@\n"
	if err := os.WriteFile(filepath.Join(root, "review.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	templates := Discover(t.TempDir())
	if len(templates) != 1 || templates[0].Name != "review" || templates[0].Description != "Review $1" {
		t.Fatalf("discovered = %+v", templates)
	}
	got := Expand(templates[0], []string{"src/main.go", "security"})
	if got != "Review src/main.go in detail. Extra: src/main.go security" {
		t.Fatalf("expanded = %q", got)
	}
	// Missing positional expands to empty.
	got = Expand(templates[0], nil)
	if got != "Review  in detail. Extra: " {
		t.Fatalf("expanded with no args = %q", got)
	}
}

func TestGetMissing(t *testing.T) {
	if _, ok := Get(t.TempDir(), "nope"); ok {
		t.Fatal("expected miss")
	}
}

func TestProjectDirsTrustGated(t *testing.T) {
	// Dirs must not panic when cwd does not exist; project roots are only
	// added when trust allows them (disabled trust allows everything).
	dirs := Dirs(filepath.Join(t.TempDir(), "nonexistent"))
	if len(dirs) < 1 {
		t.Fatalf("expected at least the user dir, got %v", dirs)
	}
	if !filepath.IsAbs(dirs[0]) || !contains(dirs[0], "prompts") {
		t.Fatalf("first dir = %s", dirs[0])
	}
	_ = storage.ConfigDir
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	}()
}
