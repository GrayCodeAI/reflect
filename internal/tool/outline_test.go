package tool

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutlineOneReportsRemainingDeclarations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "many.go")
	var b strings.Builder
	b.WriteString("package many\n\n")
	for i := 0; i < 104; i++ {
		fmt.Fprintf(&b, "func F%d() {}\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := outlineOne(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "... (5 more declarations)") {
		t.Fatalf("expected remaining count, got:\n%s", out)
	}
	if strings.Count(out, "func F") != 99 {
		t.Fatalf("expected 99 declarations after the package line, got %d", strings.Count(out, "func F"))
	}
}

func TestOutlineHeadTailHandlesLongLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "long.txt")
	long := strings.Repeat("x", 200_000)
	var b strings.Builder
	b.WriteString(long)
	b.WriteString("\n")
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "line-%d\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := outlineHeadTail(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "error reading") {
		t.Fatalf("long line was not tolerated: %s", out)
	}
	if !strings.Contains(out, "line-49") {
		t.Fatalf("tail content missing:\n%s", out)
	}
}
