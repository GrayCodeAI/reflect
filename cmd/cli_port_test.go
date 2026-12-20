package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestParseReadSelector(t *testing.T) {
	for in, wantPath := range map[string]string{
		"foo.go": "foo.go", "foo.go:50-100": "foo.go",
		"foo.go:raw": "foo.go", "foo.go:50": "foo.go",
		"foo.go:50-": "foo.go",
	} {
		if got, _, _, _ := parseReadSelector(in); got != wantPath {
			t.Errorf("parseReadSelector(%q) path = %q, want %q", in, got, wantPath)
		}
	}
	p, s, e, raw := parseReadSelector("x.go:10-20")
	if p != "x.go" || s != 10 || e != 20 || raw {
		t.Fatalf("got %q %d %d %v", p, s, e, raw)
	}
	if _, _, _, raw := parseReadSelector("x.go:raw"); !raw {
		t.Fatal("expected raw=true")
	}
	if _, s, _, _ := parseReadSelector("x.go:50-"); s != 50 {
		t.Fatalf("start = %d, want 50", s)
	}
}

func TestSplitGrepMatch(t *testing.T) {
	p, n, ok := splitGrepMatch("  /abs/path/file.go:17: func main() {}")
	if !ok || p != "/abs/path/file.go" || n != 17 {
		t.Fatalf("got %q %d %v", p, n, ok)
	}
	if _, _, ok := splitGrepMatch("/abs/path/file.go"); ok {
		t.Fatal("header line should not parse as a match")
	}
	if _, _, ok := splitGrepMatch("  /x:12: text"); !ok {
		t.Fatal("expected match")
	}
}

func TestTransformGrepOutput(t *testing.T) {
	out := "/a/b.go\n  /a/b.go:1: alpha\n  /a/b.go:2: beta\n/a/c.go\n  /a/c.go:5: alpha"
	if got := transformGrepOutput(out, true, false); got != "/a/b.go\n/a/c.go" {
		t.Fatalf("files view = %q", got)
	}
	if got := transformGrepOutput(out, false, true); got != "/a/b.go: 2\n/a/c.go: 1" {
		t.Fatalf("count view = %q", got)
	}
	if got := transformGrepOutput(out, false, false); got != out {
		t.Fatal("passthrough changed output")
	}
}

func TestRunReadRange(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(p, []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()
	var buf bytes.Buffer
	readCmd.SetOut(&buf)
	readCmd.SetErr(&buf)
	if err := runRead(readCmd, []string{"sample.txt:2-3"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("two")) || !bytes.Contains(buf.Bytes(), []byte("three")) {
		t.Fatalf("output missing lines: %q", buf.String())
	}
	if bytes.Contains(buf.Bytes(), []byte("one")) {
		t.Fatalf("output leaked line 1: %q", buf.String())
	}
}

func TestRunGrepFilesAndCount(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("func main() {}\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte("nothing here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Chdir into the test dir so the grep tool's guard resolves ".".
	orig, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(orig) }()

	old := grepFiles
	defer func() { grepFiles = old }()
	grepFiles = true
	var buf bytes.Buffer
	grepCmd.SetOut(&buf)
	grepCmd.SetErr(&buf)
	if err := runGrep(grepCmd, []string{"func main", "."}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("a.go")) || bytes.Contains(buf.Bytes(), []byte("b.go")) {
		t.Fatalf("files output = %q", buf.String())
	}
	grepFiles = false
	grepCount = true
	defer func() { grepCount = false }()
	buf.Reset()
	if err := runGrep(grepCmd, []string{"func main", "."}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("a.go: 2")) {
		t.Fatalf("count output = %q", buf.String())
	}
}

func TestPSFindUnit(t *testing.T) {
	units := []psUnit{{Name: "abc123def456", Kind: "bg"}, {Name: "daemon", Kind: "daemon"}}
	if u, ok := psFindUnit(units, "abc123"); !ok || u.Name != "abc123def456" {
		t.Fatalf("short match failed: %+v %v", u, ok)
	}
	if _, ok := psFindUnit(units, "nope"); ok {
		t.Fatal("unexpected match")
	}
}
