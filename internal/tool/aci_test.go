package tool

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShapeEmptyOutput(t *testing.T) {
	if got := ShapeEmptyOutput(""); got != ACISuccessNoOutput {
		t.Errorf("empty -> %q, want %q", got, ACISuccessNoOutput)
	}
	if got := ShapeEmptyOutput("  \n"); got != ACISuccessNoOutput {
		t.Errorf("whitespace -> %q, want %q", got, ACISuccessNoOutput)
	}
	if got := ShapeEmptyOutput("hi"); got != "hi" {
		t.Errorf("non-empty -> %q", got)
	}
}

func TestFormatLineWindowShortRangeUnchangedFormat(t *testing.T) {
	lines := []string{"one", "two", "three"}
	got := FormatLineWindow("f.txt", lines, 2, 2)
	if got != "   2 | two\n" {
		t.Errorf("short window = %q, want historical numbered format", got)
	}
}

func TestFormatLineWindowTruncatesTo100(t *testing.T) {
	lines := make([]string, 250)
	for i := range lines {
		lines[i] = fmt.Sprintf("line%d", i+1)
	}
	got := FormatLineWindow("big.txt", lines, 1, 0)
	if !strings.HasPrefix(got, "big.txt:1-100 (of 250 lines)\n") {
		t.Errorf("window header missing:\n%.120s", got)
	}
	if !strings.Contains(got, " 100 | line100\n") {
		t.Error("line 100 should be shown")
	}
	if strings.Contains(got, "101 |") {
		t.Error("line 101 must be windowed out")
	}
	if !strings.Contains(got, "offset=101") {
		t.Error("footer should name the continuation offset")
	}
}

func TestReadWindowsLongFiles(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	for i := 1; i <= 250; i++ {
		fmt.Fprintf(&sb, "line%d\n", i)
	}
	path := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(map[string]string{"path": path})
	out, err := FileReadTool{}.Execute(testCtx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "of 250 lines") || strings.Contains(out, "101 |") {
		t.Errorf("long read not windowed:\n%.200s", out)
	}
	// Short files still return verbatim (existing contract).
	short := filepath.Join(dir, "small.txt")
	os.WriteFile(short, []byte("hello world"), 0o644)
	in, _ = json.Marshal(map[string]string{"path": short})
	out, err = FileReadTool{}.Execute(testCtx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if out != "hello world" {
		t.Errorf("short read = %q, want verbatim", out)
	}
}

func TestReadEmptyFileShapesNoOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.txt")
	os.WriteFile(path, []byte{}, 0o644)
	in, _ := json.Marshal(map[string]string{"path": path})
	out, err := FileReadTool{}.Execute(testCtx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if out != ACISuccessNoOutput {
		t.Errorf("empty read = %q, want %q", out, ACISuccessNoOutput)
	}
}

func TestGrepFilenameFirstGrouping(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "b.go"), []byte("package b\n// needle-b\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n// needle-a\n// needle-a2\n"), 0o644)
	out, err := runGrepFixture(t, testCtx(), dir, "needle")
	if err != nil {
		t.Fatal(err)
	}
	// First line is a filename header, groups sorted by filename.
	lines := strings.Split(out, "\n")
	if !strings.HasSuffix(lines[0], "a.go") {
		t.Fatalf("first line should be filename-first header, got %q\n%s", lines[0], out)
	}
	if !strings.Contains(out, "a.go:2:") || !strings.Contains(out, "b.go:2:") {
		t.Errorf("matches should keep path:line: prefix:\n%s", out)
	}
	if strings.Index(out, "a.go") > strings.Index(out, "b.go") {
		t.Errorf("a.go group should precede b.go:\n%s", out)
	}
}

func TestGrepNoMatchesShapesNoOutput(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644)
	out, err := runGrepFixture(t, testCtx(), dir, "needle-absent")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "No matches found") || !strings.Contains(out, ACISuccessNoOutput) {
		t.Errorf("empty grep = %q", out)
	}
}

func TestBashEmptySuccessShapesNoOutput(t *testing.T) {
	in, _ := json.Marshal(map[string]string{"command": "true"})
	out, err := BashTool{}.Execute(testCtx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if out != ACISuccessNoOutput {
		t.Errorf("empty bash success = %q, want %q", out, ACISuccessNoOutput)
	}
}

func TestGlobNoMatchesShapesNoOutput(t *testing.T) {
	in, _ := json.Marshal(map[string]string{"pattern": "**/*.nomatch", "path": t.TempDir()})
	out, err := GlobTool{}.Execute(testCtx(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, ACISuccessNoOutput) {
		t.Errorf("empty glob = %q", out)
	}
}
