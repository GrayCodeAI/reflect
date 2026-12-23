package permissions

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileNamesFollowLinks(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{filepath.Join(root, "src"), outside} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(root, "in"):       "src",
		filepath.Join(root, "out"):      outside,
		filepath.Join(root, "dangling"): "src/later",
		filepath.Join(root, "loop"):     "loop",
		filepath.Join(base, "alias"):    root,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Skip(err)
		}
	}
	alias := filepath.Join(base, "alias")

	for _, tt := range []struct {
		root, file, real, rel string
	}{
		{root, "src/new/a.go", root + "/src/new/a.go", "src/new/a.go"},
		{root, "in/a.go", root + "/src/a.go", "src/a.go"},
		{root, root + "/out/../a.go", root + "/a.go", "a.go"}, // the tools clean a path before they follow links
		{root, "dangling", root + "/src/later", "src/later"},
		{root, "out/a.go", outside + "/a.go", ""},
		{root, "loop", root + "/loop", "loop"},
		{alias, "in/a.go", alias + "/src/a.go", "src/a.go"},
		{alias, root + "/a.go", alias + "/a.go", "a.go"},
	} {
		real, _ := FileNames(tt.root, tt.file)
		rel := ""
		if len(real) > 1 && !filepath.IsAbs(real[1]) {
			rel = real[1]
		}
		if real[0] != tt.real || rel != tt.rel {
			t.Errorf("FileNames(%s, %s) = %q, want %s and %q", tt.root, tt.file, real, tt.real, tt.rel)
		}
	}

	// A rule may name the workspace, or a directory outside, by a link.
	real, _ := FileNames(alias, "src/a.go")
	for _, pattern := range []string{alias + "/src/**", root + "/src/*", "src/"} {
		rules := NewRememberedRules()
		rules.Add(RememberedRule{Tool: "Write", Pattern: pattern, Allow: true})
		covered := false
		for _, name := range real {
			allowed, _ := rules.Check("Write", name, name, time.Now())
			covered = covered || allowed
		}
		if !covered {
			t.Errorf("rule %s does not cover %q", pattern, real)
		}
	}
}

func TestPathPatterns(t *testing.T) {
	for _, tt := range []struct {
		pattern, name string
		allow, want   bool
	}{
		{"*.env", "/p/a/x.env", false, true},
		{"*.env", "/p/a/x.env", true, false}, // only names inside the workspace
		{"*.env", "a/x.env", true, true},
		{"src/**", "src", true, true},
		{"src/**", "src/a/b.go", true, true},
		{"src/**", "lib/src/b.go", false, false},
		{"src/**/*.go", "src/b.go", true, true},
		{"src/**/*.go", "src/b.md", true, false},
		{"/Users/**/secrets/*", "/Users/me/p/secrets/k", true, true},
		{"/Users/**/secrets/*", "/Users/me/p/secret/k", true, false},
		{"~/secrets/*", os.Getenv("HOME") + "/secrets/k", false, true},
		{"[", "a", false, false},
	} {
		if got := nameMatches(tt.pattern, tt.name, tt.allow); got != tt.want {
			t.Errorf("%q covers %q (allow %v) = %v, want %v", tt.pattern, tt.name, tt.allow, got, tt.want)
		}
	}
}
