package analytics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// The 50000-byte combined-transcript cut must not tear a multi-byte
// rune straddling it before the analysis callback sees the text.
func TestGenerateInsightsAstralCutStaysValidUTF8(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", stateDir)
	dir := storage.SessionsDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("a", 49999) + "\U0001F680" + strings.Repeat("b", 100)
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var got string
	_, err := GenerateInsights(1, func(combined string) ([]InsightsFacet, error) {
		got = combined
		return nil, nil
	})
	if err != nil {
		t.Fatalf("GenerateInsights: %v", err)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("analysis input is not valid UTF-8 (len=%d)", len(got))
	}
	if len(got) > 50000 {
		t.Fatalf("analysis input exceeds the cap: %d bytes", len(got))
	}
}
