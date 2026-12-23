package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileChangesShowOnlyWhatChanged(t *testing.T) {
	dir := t.TempDir()
	var lines []string
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("line %d", i+1))
	}
	text := strings.Join(lines, "\n") + "\n"
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("edited.txt", text)
	write("same.txt", "untouched\n")
	write("gone.txt", "bye\n")
	write("binary.bin", "\x00\x01")
	write("large.txt", strings.Repeat("x", maxShownFile+1))

	c := &fileChanges{dir: dir}
	for _, name := range []string{"edited.txt", "same.txt", "gone.txt", "new.txt", "binary.bin", "large.txt"} {
		c.begin(name)
	}
	write("edited.txt", strings.Replace(text, "line 20\n", "line twenty\nand a half\n", 1))
	c.begin(filepath.Join(dir, "edited.txt")) // a second write keeps the first state
	write("new.txt", "token=hunter2\n")
	write("binary.bin", "\x00\x02")
	write("large.txt", "small now")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}

	redact := func(s string) string { return strings.ReplaceAll(s, "hunter2", "[hidden]") }
	var got []FileChange
	c.done(func(before, after shownFile) { got = append(got, fileChange(before, after, redact)) })
	want := []FileChange{
		{
			Path: filepath.Join(dir, "edited.txt"), Line: 17,
			Old: "line 17\nline 18\nline 19\nline 20\nline 21\nline 22\nline 23\n",
			New: "line 17\nline 18\nline 19\nline twenty\nand a half\nline 21\nline 22\nline 23\n",
		},
		{Path: filepath.Join(dir, "gone.txt"), Old: "bye\n", Line: 1, Deleted: true},
		{Path: filepath.Join(dir, "new.txt"), New: "token=[hidden]\n", Line: 1, Created: true},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d changes, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("change %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
}

func TestChangedPartOfRepeatedLines(t *testing.T) {
	// The shared start and end must not overlap when lines repeat.
	old, now, line := changedPart("a\na\na\n", "a\na\na\na\n")
	if strings.Count(now, "a") != strings.Count(old, "a")+1 || line != 1 {
		t.Fatalf("old %q new %q line %d", old, now, line)
	}
}
