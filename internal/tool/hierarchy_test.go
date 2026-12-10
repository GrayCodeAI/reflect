package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hierarchyTestCtx(root string, claim func(string) bool) context.Context {
	return WithToolContext(context.Background(), &ToolContext{
		WorkingDir:         root,
		AllowedDirectories: []string{root},
		HierarchyClaim:     claim,
	})
}

func writeToolHierarchyFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFileReadToolHierarchyScopedRuleAndDedup(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeToolHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"),
		"---\npaths: [\"**/*.go\"]\n---\nGO-RULE-MARKER\n")
	writeToolHierarchyFile(t, filepath.Join(root, "src", "main.go"), "package main\n")

	seen := map[string]bool{}
	claim := func(p string) bool {
		if seen[p] {
			return false
		}
		seen[p] = true
		return true
	}
	ctx := hierarchyTestCtx(root, claim)
	input := json.RawMessage(`{"path":"` + filepath.Join(root, "src", "main.go") + `"}`)

	out, err := (FileReadTool{}).Execute(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "package main") {
		t.Fatalf("file content missing: %q", out)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected scoped rule appended on matching read: %q", out)
	}

	out2, err := (FileReadTool{}).Execute(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}

	writeToolHierarchyFile(t, filepath.Join(root, "notes.txt"), "notes\n")
	out3, err := (FileReadTool{}).Execute(ctx, json.RawMessage(`{"path":"`+filepath.Join(root, "notes.txt")+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out3, "GO-RULE-MARKER") {
		t.Fatalf("scoped rule must not fire for non-matching path: %q", out3)
	}
}

func TestFileReadToolHierarchySubtreeAgents(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeToolHierarchyFile(t, filepath.Join(root, "sub", "AGENTS.md"), "SUBTREE-INSTRUCTIONS\n")
	writeToolHierarchyFile(t, filepath.Join(root, "sub", "file.txt"), "data\n")

	ctx := hierarchyTestCtx(root, nil) // nil claim = always emit
	out, err := (FileReadTool{}).Execute(ctx, json.RawMessage(`{"path":"`+filepath.Join(root, "sub", "file.txt")+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "SUBTREE-INSTRUCTIONS") {
		t.Fatalf("expected subtree AGENTS.md appended: %q", out)
	}
}
