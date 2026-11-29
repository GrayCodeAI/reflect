package tool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZZPathSecurityRegressionSymlinkAncestor(t *testing.T) {
	allowed := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(allowed, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip(err)
	}
	target := filepath.Join(link, "deep", "secret.txt")
	os.MkdirAll(filepath.Join(outside, "deep"), 0o700)
	os.WriteFile(filepath.Join(outside, "deep", "secret.txt"), []byte("secret"), 0o600)

	ctx := pathBoundedContext(t, allowed)
	in, _ := json.Marshal(map[string]any{"path": target})
	if _, err := (FileReadTool{}).Execute(ctx, in); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("read: expected outside, got %v", err)
	}
	in, _ = json.Marshal(map[string]any{"path": target, "content": "evil"})
	if _, err := (FileWriteTool{}).Execute(ctx, in); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("write: expected outside, got %v", err)
	}
	in, _ = json.Marshal(map[string]any{"file_path": target})
	if _, err := (OutlineTool{}).Execute(ctx, in); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("outline: expected outside, got %v", err)
	}
}

func TestZZPathSecurityRegressionOutlineGuard(t *testing.T) {
	allowed := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.txt")
	os.WriteFile(target, []byte("package main\nfunc Foo(){}\n"), 0o600)
	ctx := pathBoundedContext(t, allowed)
	in, _ := json.Marshal(map[string]any{"file_path": target})
	if _, err := (OutlineTool{}).Execute(ctx, in); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("expected outside, got %v", err)
	}
}

func TestZZPathSecurityRegressionGlobDoubleStar(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700)
	os.WriteFile(filepath.Join(dir, "root.go"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "a", "nested.go"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "a", "b", "deep.go"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "a", "note.txt"), []byte("x"), 0o600)

	ctx := testCtx()
	in, _ := json.Marshal(map[string]any{"pattern": "**/*.go", "path": dir})
	out, err := (GlobTool{}).Execute(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"root.go", "nested.go", "deep.go"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %s in output: %s", want, out)
		}
	}
	if strings.Contains(out, "note.txt") {
		t.Fatal("should not include note.txt")
	}
}

func TestZZPathSecurityRegressionTraversal(t *testing.T) {
	allowed := t.TempDir()
	outside := t.TempDir()
	base := filepath.Base(outside)
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600)

	ctx := pathBoundedContext(t, allowed)
	trav := filepath.Join(allowed, "..", base, "secret.txt")
	in, _ := json.Marshal(map[string]any{"path": trav})
	if _, err := (FileReadTool{}).Execute(ctx, in); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("read: expected outside, got %v", err)
	}
	travW := filepath.Join(allowed, "..", base, "evil.txt")
	in, _ = json.Marshal(map[string]any{"path": travW, "content": "evil"})
	if _, err := (FileWriteTool{}).Execute(ctx, in); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("write: expected outside, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); err == nil {
		t.Fatal("file created outside")
	}
}
