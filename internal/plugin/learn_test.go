package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// The per-file content cut must not tear a multi-byte rune straddling
// it (the content enters the advisor prompt).
func TestGatherDeepSourceInfoAstralCutStaysValidUTF8(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("a", 1999) + "\U0001F680" + strings.Repeat("b", 100)
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got := GatherDeepSourceInfo(dir)
	if !utf8.ValidString(got) {
		t.Fatalf("deep source info is not valid UTF-8 (len=%d)", len(got))
	}
	if !strings.Contains(got, "(truncated)") {
		t.Fatalf("expected truncation marker:\n%.200q", got)
	}
}
