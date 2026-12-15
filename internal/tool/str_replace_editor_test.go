package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func strReplaceCtx(dir string) context.Context {
	return WithToolContext(context.Background(), &ToolContext{
		WorkingDir:         dir,
		AllowedDirectories: []string{dir},
	})
}

func TestStrReplaceEditor_CreateViewReplaceInsert(t *testing.T) {
	dir := t.TempDir()
	ctx := strReplaceCtx(dir)
	ed := StrReplaceEditorTool{}
	target := filepath.Join(dir, "sample.txt")

	// create
	createInput, _ := json.Marshal(map[string]any{
		"command":   "create",
		"path":      target,
		"file_text": "alpha\nbeta\ngamma\n",
	})
	out, err := ed.Execute(ctx, createInput)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if !strings.Contains(out, "File created successfully") {
		t.Fatalf("unexpected create output: %q", out)
	}

	// duplicate create must return FS_ALREADY_EXISTS
	if _, err := ed.Execute(ctx, createInput); err == nil || !strings.Contains(err.Error(), "FS_ALREADY_EXISTS") {
		t.Fatalf("expected FS_ALREADY_EXISTS, got %v", err)
	}

	// view with range [2, -1]
	viewInput, _ := json.Marshal(map[string]any{
		"command":    "view",
		"path":       target,
		"view_range": []int{2, -1},
	})
	out, err = ed.Execute(ctx, viewInput)
	if err != nil {
		t.Fatalf("view failed: %v", err)
	}
	if !strings.Contains(out, "     2  beta") || !strings.Contains(out, "     3  gamma") || strings.Contains(out, "     1  alpha") {
		t.Fatalf("unexpected view output: %q", out)
	}

	// str_replace
	repInput, _ := json.Marshal(map[string]any{
		"command": "str_replace",
		"path":    target,
		"old_str": "beta",
		"new_str": "BETA",
	})
	out, err = ed.Execute(ctx, repInput)
	if err != nil {
		t.Fatalf("str_replace failed: %v", err)
	}
	if !strings.Contains(out, "BETA") {
		t.Fatalf("expected edited snippet containing BETA, got %q", out)
	}

	// insert at line 0
	insInput, _ := json.Marshal(map[string]any{
		"command":     "insert",
		"path":        target,
		"insert_line": 0,
		"new_str":     "header",
	})
	out, err = ed.Execute(ctx, insInput)
	if err != nil {
		t.Fatalf("insert failed: %v", err)
	}
	if !strings.Contains(out, "     1  header") {
		t.Fatalf("expected header at line 1, got %q", out)
	}
}

func TestStrReplaceEditor_AmbiguousAndNotFoundErrors(t *testing.T) {
	dir := t.TempDir()
	ctx := strReplaceCtx(dir)
	ed := StrReplaceEditorTool{}
	target := filepath.Join(dir, "dup.txt")
	if err := os.WriteFile(target, []byte("dup\nmid\ndup\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ambigInput, _ := json.Marshal(map[string]any{
		"command": "str_replace",
		"path":    target,
		"old_str": "dup",
		"new_str": "one",
	})
	_, err := ed.Execute(ctx, ambigInput)
	if err == nil || !strings.Contains(err.Error(), "FS_AMBIGUOUS_EDIT") || !strings.Contains(err.Error(), "[1 3]") {
		t.Fatalf("expected FS_AMBIGUOUS_EDIT with line numbers [1 3], got %v", err)
	}

	missInput, _ := json.Marshal(map[string]any{
		"command": "str_replace",
		"path":    target,
		"old_str": "absent-line",
		"new_str": "one",
	})
	_, err = ed.Execute(ctx, missInput)
	if err == nil || !strings.Contains(err.Error(), "FS_EDIT_NOT_FOUND") {
		t.Fatalf("expected FS_EDIT_NOT_FOUND, got %v", err)
	}
}

func TestStrReplaceEditor_DirectoryViewExcludesHiddenAndClips(t *testing.T) {
	dir := t.TempDir()
	ctx := strReplaceCtx(dir)
	ed := StrReplaceEditorTool{}

	for _, sub := range []string{".git", "node_modules", "__pycache__", "pkg/sub/deep"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "a.go"), []byte("package pkg\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "sub", "deep", "hidden.go"), []byte("package deep\n"), 0o644)

	dirView, _ := json.Marshal(map[string]any{
		"command": "view",
		"path":    dir,
	})
	out, err := ed.Execute(ctx, dirView)
	if err != nil {
		t.Fatalf("dir view failed: %v", err)
	}
	if strings.Contains(out, ".git") || strings.Contains(out, "node_modules") || strings.Contains(out, "__pycache__") || strings.Contains(out, "hidden.go") {
		t.Fatalf("dir listing leaked excluded/deep entries: %s", out)
	}
	if !strings.Contains(out, filepath.Join("pkg", "a.go")) {
		t.Fatalf("dir listing missing expected level-2 file: %s", out)
	}

	largeFile := filepath.Join(dir, "large.txt")
	if err := os.WriteFile(largeFile, []byte(strings.Repeat("x", 20000)), 0o644); err != nil {
		t.Fatal(err)
	}
	viewLarge, _ := json.Marshal(map[string]any{
		"command": "view",
		"path":    largeFile,
	})
	out, err = ed.Execute(ctx, viewLarge)
	if err != nil {
		t.Fatalf("large view failed: %v", err)
	}
	if !strings.Contains(out, "<response clipped>") {
		t.Fatalf("expected <response clipped> marker on huge file output")
	}
}
