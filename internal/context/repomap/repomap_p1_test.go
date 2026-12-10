package repomap

import (
	"path/filepath"
	"strings"
	"testing"
)

// headerOrder returns the file-header lines (non-indented) in order.
func headerOrder(out string) []string {
	var headers []string
	for _, line := range strings.Split(out, "\n") {
		if line == "" || strings.HasPrefix(line, " ") {
			continue
		}
		headers = append(headers, line)
	}
	return headers
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Golden ranking (Go): hub imported by a and b ranks first; a/b follow in
// path order; lonely last. Symbol lines carry definition line numbers.
func TestGoldenGoRanking(t *testing.T) {
	root := writeTree(t, goTree())
	out, err := RepoMap(root, 1000)
	if err != nil {
		t.Fatalf("RepoMap: %v", err)
	}
	want := []string{"hub/hub.go", "a/a.go", "b/b.go", "lonely/lonely.go"}
	if got := headerOrder(out); !equalStrings(got, want) {
		t.Fatalf("golden order = %v, want %v\n%s", got, want, out)
	}
	if !strings.Contains(out, "func Connect (line 3)") {
		t.Errorf("expected Connect with line 3:\n%s", out)
	}
}

// Golden ranking (non-Go, Python): hub.py imported by a.py and b.py via
// from-imports ranks first; connect is its top symbol.
func TestGoldenPythonRanking(t *testing.T) {
	root := writeTree(t, map[string]string{
		"hub.py":    "def connect():\n    pass\n\n\nclass Session:\n    pass\n",
		"a.py":      "from hub import connect\n\n\ndef use_a():\n    connect()\n",
		"b.py":      "from hub import connect\n\n\ndef use_b():\n    connect()\n",
		"lonely.py": "def alone():\n    pass\n",
	})
	out, err := RepoMap(root, 1000)
	if err != nil {
		t.Fatalf("RepoMap: %v", err)
	}
	headers := headerOrder(out)
	if len(headers) == 0 || headers[0] != "hub.py" {
		t.Fatalf("hub.py should rank first, headers=%v\n%s", headers, out)
	}
	if !strings.Contains(out, "func connect (line 1)") {
		t.Errorf("expected python connect symbol with line:\n%s", out)
	}
}

// Symbol ranking: a symbol referenced from other files floats above an
// unreferenced one declared earlier in the same file.
func TestSymbolRankingByReferences(t *testing.T) {
	root := writeTree(t, map[string]string{
		"x/main.go": "package x\n\nfunc UnusedLocal() {}\nfunc UsedElsewhere() {}\n",
		"y/use.go":  "package y\n\nfunc Use() { _ = \"UsedElsewhere\" }\n",
	})
	out, err := RepoMap(root, 1000)
	if err != nil {
		t.Fatalf("RepoMap: %v", err)
	}
	idxUsed := strings.Index(out, "UsedElsewhere")
	idxUnused := strings.Index(out, "UnusedLocal")
	if idxUsed < 0 || idxUnused < 0 {
		t.Fatalf("symbols missing:\n%s", out)
	}
	if idxUsed > idxUnused {
		t.Errorf("UsedElsewhere should rank above UnusedLocal:\n%s", out)
	}
}

// Multi-root: files from both roots appear, prefixed by root label so
// same-named files stay distinct.
func TestRepoMapRootsMultiRoot(t *testing.T) {
	rootA := writeTree(t, goTree())
	rootB := writeTree(t, map[string]string{
		"hub/hub.go": "package hub\n\nfunc OtherHub() {}\n",
		"z/z.go":     "package z\n\nfunc Zed() {}\n",
	})
	out, err := RepoMapRoots([]string{rootA, rootB}, nil, 5000)
	if err != nil {
		t.Fatalf("RepoMapRoots: %v", err)
	}
	labelA := filepath.Base(rootA)
	labelB := filepath.Base(rootB)
	for _, want := range []string{labelA + "/hub/hub.go", labelB + "/hub/hub.go", labelB + "/z/z.go"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in multi-root map:\n%s", want, out)
		}
	}
}

// Chat files: an explicitly listed file pins first regardless of rank.
func TestRepoMapRootsChatFilesPinFirst(t *testing.T) {
	root := writeTree(t, goTree())
	out, err := RepoMapRoots([]string{root}, []string{"lonely/lonely.go"}, 1000)
	if err != nil {
		t.Fatalf("RepoMapRoots: %v", err)
	}
	if !strings.HasPrefix(out, "lonely/lonely.go\n") {
		t.Errorf("chat file should render first:\n%s", out)
	}
	// And the pin is recorded on the graph node.
	g, err := BuildRoots([]string{root}, []string{filepath.Join(root, "lonely", "lonely.go")})
	if err != nil {
		t.Fatalf("BuildRoots: %v", err)
	}
	if n := g.Nodes["lonely/lonely.go"]; n == nil || !n.Pinned {
		t.Errorf("absolute chat file should pin by suffix, node=%+v", n)
	}
}

// Token budget holds across a multi-root build.
func TestRepoMapRootsTokenBudget(t *testing.T) {
	rootA := writeTree(t, goTree())
	rootB := writeTree(t, goTree())
	out, err := RepoMapRoots([]string{rootA, rootB}, []string{"lonely/lonely.go"}, 40)
	if err != nil {
		t.Fatalf("RepoMapRoots: %v", err)
	}
	if EstimateTokens(out) > 40 {
		t.Errorf("multi-root map exceeds budget: %d tokens\n%s", EstimateTokens(out), out)
	}
	if !strings.HasPrefix(out, filepath.Base(rootA)+"/lonely/lonely.go") &&
		!strings.HasPrefix(out, filepath.Base(rootB)+"/lonely/lonely.go") {
		t.Errorf("pinned chat file should lead under budget:\n%s", out)
	}
}

// FindSymbol locates definitions with line numbers for @symbol expansion.
func TestFindSymbol(t *testing.T) {
	root := writeTree(t, goTree())
	g, err := Build(root)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	locs := g.FindSymbol("Connect")
	if len(locs) != 1 || locs[0].Path != "hub/hub.go" || locs[0].Line != 3 {
		t.Errorf("FindSymbol(Connect) = %+v", locs)
	}
	if locs := g.FindSymbol("Nope"); len(locs) != 0 {
		t.Errorf("FindSymbol(Nope) = %+v, want none", locs)
	}
}
