package tool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPresentTool_ValidatesAndReportsMetadata(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.md")
	if err := os.WriteFile(report, []byte("# Report\nAll clear.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var delivered []PresentedFileSpec
	ctx := WithToolContext(strReplaceCtx(dir), &ToolContext{
		WorkingDir:         dir,
		AllowedDirectories: []string{dir},
		OnDeliverables: func(files []PresentedFileSpec) {
			delivered = append(delivered, files...)
		},
	})

	ed := PresentTool{}
	raw, _ := json.Marshal(map[string]any{
		"files": []map[string]any{
			{"path": "report.md", "description": "Final summary"},
		},
	})
	out, err := ed.Execute(ctx, raw)
	if err != nil {
		t.Fatalf("Present failed: %v", err)
	}
	if !strings.Contains(out, "Presented ") || !strings.Contains(out, "markdown") {
		t.Fatalf("unexpected Present output: %q", out)
	}
	if len(delivered) != 1 || delivered[0].LangHint != "md" || delivered[0].Bytes == 0 {
		t.Fatalf("unexpected OnDeliverables payload: %+v", delivered)
	}

	// Missing file returns FS_NOT_FOUND.
	missingRaw, _ := json.Marshal(map[string]any{
		"files": []map[string]any{{"path": "nope.pdf"}},
	})
	if _, err := ed.Execute(ctx, missingRaw); err == nil || !strings.Contains(err.Error(), "FS_NOT_FOUND") {
		t.Fatalf("expected FS_NOT_FOUND, got %v", err)
	}

	// Directory returns FS_NOT_REGULAR_FILE.
	dirRaw, _ := json.Marshal(map[string]any{
		"files": []map[string]any{{"path": dir}},
	})
	if _, err := ed.Execute(ctx, dirRaw); err == nil || !strings.Contains(err.Error(), "FS_NOT_REGULAR_FILE") {
		t.Fatalf("expected FS_NOT_REGULAR_FILE on dir, got %v", err)
	}
}
