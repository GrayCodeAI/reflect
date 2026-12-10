package tool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stubLSPFormat(t *testing.T, fn func(ctx context.Context, path string) (bool, error)) {
	t.Helper()
	orig := lspFormatFile
	lspFormatFile = fn
	t.Cleanup(func() { lspFormatFile = orig })
}

func writeInput(t *testing.T, content string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]string{"path": "formatted.go", "content": content})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPostWriteLSPFormatDefaultOff(t *testing.T) {
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "")
	called := false
	stubLSPFormat(t, func(context.Context, string) (bool, error) { called = true; return true, nil })
	if note := postWriteLSPFormat(testCtx(), "x.go"); note != "" {
		t.Errorf("default-off must produce no note, got %q", note)
	}
	if called {
		t.Error("default-off must not invoke the formatter")
	}
}

func TestWriteLSPFormatAppliedNote(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "1")
	stubLSPFormat(t, func(context.Context, string) (bool, error) { return true, nil })

	out, err := (FileWriteTool{}).Execute(testCtx(), writeInput(t, "package main\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "LSP formatting applied") {
		t.Errorf("expected formatting note in %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "formatted.go")); err != nil {
		t.Errorf("write must still land: %v", err)
	}
}

func TestWriteLSPFormatFailureIsNonFatalWarning(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "1")
	stubLSPFormat(t, func(context.Context, string) (bool, error) { return false, errors.New("server exploded") })

	out, err := (FileWriteTool{}).Execute(testCtx(), writeInput(t, "package main\n"))
	if err != nil {
		t.Fatalf("format failure must not fail the write: %v", err)
	}
	if !strings.Contains(out, "format-on-edit warning") || !strings.Contains(out, "server exploded") {
		t.Errorf("expected warning note in %q", out)
	}
}

func TestEditLSPFormatFailureIsNonFatalWarning(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "on")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package main\n// old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stubLSPFormat(t, func(context.Context, string) (bool, error) { return false, errors.New("nope") })

	in, _ := json.Marshal(map[string]string{"path": "a.go", "old_str": "// old", "new_str": "// new"})
	out, err := (FileEditTool{}).Execute(testCtx(), in)
	if err != nil {
		t.Fatalf("format failure must not fail the edit: %v", err)
	}
	if !strings.Contains(out, "format-on-edit warning") {
		t.Errorf("expected warning note in %q", out)
	}
}
