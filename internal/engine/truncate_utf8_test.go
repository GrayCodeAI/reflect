package engine

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// Astral-plane fixture rune (4 bytes) and CJK fixture rune (3 bytes).
const (
	engineAstral = "😀" // U+1F600
	engineCJK    = "界" // U+754C
)

// truncateToolOutput's byte cap lands 2 bytes into an astral rune; the
// kept prefix must snap back and the dropped remainder fed to the
// elision marker must start at the snapped boundary.
func TestTruncateToolOutputUTF8Boundary(t *testing.T) {
	output := strings.Repeat("a", 1998) + strings.Repeat(engineAstral, 100)
	got := truncateToolOutput(output, 2000)
	want := strings.Repeat("a", 1998) + "\n... (truncated)"
	if got != want {
		t.Fatalf("truncateToolOutput len=%d valid=%v, want %d a's + marker",
			len(got), utf8.ValidString(got), 1998)
	}
	if !utf8.ValidString(got) {
		t.Fatal("result is not valid UTF-8 (torn rune at the cap)")
	}

	cjk := strings.Repeat("b", 99) + strings.Repeat(engineCJK, 50)
	gotCJK := truncateToolOutput(cjk, 100)
	wantCJK := strings.Repeat("b", 99) + "\n... (truncated)"
	if gotCJK != wantCJK {
		t.Fatalf("cjk truncateToolOutput len=%d valid=%v, want 99 b's + marker",
			len(gotCJK), utf8.ValidString(gotCJK))
	}

	if got := truncateToolOutput("short", 2000); got != "short" {
		t.Fatalf("under-cap output changed: %q", got)
	}
}

// The no-splice fallbacks in truncateOutputStructurally (plain text with
// no newline before the cap, and single-line JSON with no top-level
// comma) must snap to a rune boundary instead of slicing raw bytes.
func TestTruncateOutputStructurallyUTF8Fallback(t *testing.T) {
	t.Run("plain text fallback", func(t *testing.T) {
		output := strings.Repeat("a", 98) + strings.Repeat(engineAstral, 20)
		got := truncateOutputStructurally(output, 100)
		want := strings.Repeat("a", 98) + "\n... (truncated)"
		if got != want {
			t.Fatalf("len=%d valid=%v, want %d a's + marker",
				len(got), utf8.ValidString(got), 98)
		}
		if !utf8.ValidString(got) {
			t.Fatal("result is not valid UTF-8 (torn rune at the cap)")
		}
	})

	t.Run("single-line JSON fallback", func(t *testing.T) {
		output := `{"data":"` + strings.Repeat(engineAstral, 30)
		got := truncateOutputStructurally(output, 20)
		want := `{"data":"` + strings.Repeat(engineAstral, 2) + "\n... (truncated)"
		if got != want {
			t.Fatalf("len=%d valid=%v, want snapped JSON prefix %q + marker",
				len(got), utf8.ValidString(got), `{"data":"`+strings.Repeat(engineAstral, 2))
		}
		if !utf8.ValidString(got) {
			t.Fatal("result is not valid UTF-8 (torn rune at the cap)")
		}
	})

	t.Run("over-cap guard does not panic", func(t *testing.T) {
		if got := truncateOutputStructurally("short", 500); got != "short" {
			t.Fatalf("under-cap output changed: %q", got)
		}
	})
}

// The spill preview cut lands 2 bytes into an astral rune; the preview
// snaps back, the elision verdict is computed over the post-snap
// remainder, and the byte-count notice still reports the full output
// size (the file holds every byte).
func TestMaybeSpillToolOutputPreviewUTF8Boundary(t *testing.T) {
	t.Setenv("REFLECT_CACHE_DIR", t.TempDir())
	output := strings.Repeat("a", 1998) + strings.Repeat(engineAstral, 100) + strings.Repeat("b", 15000)
	got := maybeSpillToolOutput(output, "Bash", "call-utf8")
	if !utf8.ValidString(got) {
		t.Fatal("spill result is not valid UTF-8 (torn rune in the preview)")
	}
	if !strings.Contains(got, fmt.Sprintf("(%d bytes)", len(output))) {
		t.Fatalf("byte-count notice must report the full output size %d, got:\n%s", len(output), got[:200])
	}
	wantPreview := strings.Repeat("a", 1998) + "\n... (see file for full output)"
	if !strings.Contains(got, "Preview:\n"+wantPreview+"\n\nUse Read") {
		t.Fatalf("preview = %q, want snapped %d-byte preview %q", got, 1998, wantPreview)
	}
	if strings.Contains(got, engineAstral) {
		t.Fatal("partial astral rune leaked into the spill preview")
	}
}
