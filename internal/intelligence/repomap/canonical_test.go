package repomap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCanonicalTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

var canonicalHubTree = map[string]string{
	"hub/hub.go":       "package hub\n\nfunc Connect() {}\n",
	"a/a.go":           "package a\n\nimport \"example.com/m/hub\"\n\nfunc UseA() { hub.Connect() }\n",
	"b/b.go":           "package b\n\nimport \"example.com/m/hub\"\n\nfunc UseB() { hub.Connect() }\n",
	"lonely/lonely.go": "package lonely\n\nfunc Alone() {}\n",
}

// Generate (deprecated for prompt maps) now orders files by the
// canonical context/repomap rank: most-referenced hub first.
func TestGenerateOrdersByCanonicalRank(t *testing.T) {
	dir := writeCanonicalTree(t, canonicalHubTree)
	rm, err := Generate(dir, Options{MaxFiles: 100, MaxTokens: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if len(rm.Files) == 0 || rm.Files[0].Path != "hub/hub.go" {
		t.Fatalf("expected hub/hub.go first, got %+v", rm.Files)
	}
}

// GenerateRoots merges roots with label prefixes and pins chat files.
func TestGenerateRootsPrefixesAndPins(t *testing.T) {
	rootA := writeCanonicalTree(t, canonicalHubTree)
	rootB := writeCanonicalTree(t, map[string]string{
		"z/z.go": "package z\n\nfunc Zed() {}\n",
	})
	rm, err := GenerateRoots([]string{rootA, rootB}, []string{"lonely/lonely.go"}, Options{MaxFiles: 100, MaxTokens: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if len(rm.Files) == 0 {
		t.Fatal("no files")
	}
	if !strings.HasSuffix(rm.Files[0].Path, "lonely/lonely.go") {
		t.Errorf("chat file should pin first, got %q", rm.Files[0].Path)
	}
	prefixA := filepath.Base(rootA) + "/hub/hub.go"
	found := false
	for _, fm := range rm.Files {
		if fm.Path == prefixA {
			found = true
		}
	}
	if !found {
		t.Errorf("missing label-prefixed %q in %+v", prefixA, rm.Files)
	}
}
