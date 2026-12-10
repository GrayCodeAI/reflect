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

func hierarchyClaimFunc() func(string) bool {
	seen := map[string]bool{}
	return func(p string) bool {
		if seen[p] {
			return false
		}
		seen[p] = true
		return true
	}
}

// setupHierarchyTriggerRoot builds a repo root with one **/*.go-scoped rule
// and a session context whose HierarchyClaim dedups per instruction file.
func setupHierarchyTriggerRoot(t *testing.T) (string, context.Context) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeToolHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"),
		"---\npaths: [\"**/*.go\"]\n---\nGO-RULE-MARKER\n")
	return root, hierarchyTestCtx(root, hierarchyClaimFunc())
}

func hierarchyJSONInput(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGrepToolHierarchyTriggerAndDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	writeToolHierarchyFile(t, filepath.Join(root, "src", "main.go"), "package main\n// needle-here\n")
	writeToolHierarchyFile(t, filepath.Join(root, "src", "other.go"), "package main\n// needle-here-too\n")

	grep := func(pattern string) (string, error) {
		return (GrepTool{}).Execute(ctx, hierarchyJSONInput(t, GrepInput{Path: root, Pattern: pattern}))
	}
	out, err := grep("needle-here")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "needle-here") {
		t.Fatalf("grep match missing: %q", out)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected scoped rule appended on matching grep: %q", out)
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Fatalf("rule applicable to two matched files must append once per call, got %d: %q", n, out)
	}

	out2, err := grep("needle-here")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2, "needle-here") || strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}
}

func TestGrepToolHierarchyNoTriggerOnNoMatchBinaryOrError(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	writeToolHierarchyFile(t, filepath.Join(root, "src", "main.go"), "hello\n")
	writeToolHierarchyFile(t, filepath.Join(root, "notes.txt"), "txtonly-needle\n")
	if err := os.WriteFile(filepath.Join(root, "src", "binary.go"), []byte("\x7fELF\x00needle-binary"), 0o644); err != nil {
		t.Fatal(err)
	}

	grep := func(pattern string) (string, error) {
		return (GrepTool{}).Execute(ctx, hierarchyJSONInput(t, GrepInput{Path: root, Pattern: pattern}))
	}

	// No matches: nothing accessed, no trigger.
	out, err := grep("absent-needle")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("no-match grep must not trigger hierarchy delivery: %q", out)
	}
	// Error: invalid regex.
	if out, err := grep("["); err == nil || out != "" {
		t.Fatalf("invalid regex: got %q, %v", out, err)
	}
	// Match only in a non-.go file: scoped go rule does not apply.
	out, err = grep("txtonly-needle")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "txtonly-needle") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("txt match must not trigger the go rule: %q", out)
	}
	// Match only inside a binary .go file: binary files are skipped by
	// the scan, so they cannot trigger.
	out, err = grep("needle-binary")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") || strings.Contains(out, "needle-binary") {
		t.Fatalf("binary-only grep must not trigger hierarchy delivery: %q", out)
	}
	// None of the above consumed the claim: a text .go match delivers.
	out, err = grep("hello")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by no-match/error/binary greps: %q", out)
	}
}

func TestGlobToolHierarchyTriggerAndDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	writeToolHierarchyFile(t, filepath.Join(root, "src", "main.go"), "package main\n")
	writeToolHierarchyFile(t, filepath.Join(root, "src", "other.go"), "package main\n")

	glob := func(pattern, path string) (string, error) {
		return (GlobTool{}).Execute(ctx, hierarchyJSONInput(t, GlobInput{Pattern: pattern, Path: path}))
	}
	out, err := glob("**/*.go", root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "main.go") || !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected listing plus scoped rule on matching glob: %q", out)
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Fatalf("rule applicable to two matched files must append once per call, got %d: %q", n, out)
	}

	out2, err := glob("**/*.go", root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2, "main.go") || strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}
}

func TestGlobToolHierarchyNoTriggerOnBinaryErrorOrNoMatch(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "blob.go"), []byte("\x7fELF\x00blob"), 0o644); err != nil {
		t.Fatal(err)
	}

	glob := func(pattern, path string) (string, error) {
		return (GlobTool{}).Execute(ctx, hierarchyJSONInput(t, GlobInput{Pattern: pattern, Path: path}))
	}

	// Only a binary file matches: listed, but no trigger.
	out, err := glob("**/*.go", root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "blob.go") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("binary-only glob must list without triggering: %q", out)
	}
	// No matches.
	out, err = glob("**/*.rs", root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("no-match glob must not trigger: %q", out)
	}
	// Error: search root outside the allowed directories.
	if out, err := glob("**/*.go", t.TempDir()); err == nil || out != "" {
		t.Fatalf("outside-root glob: got %q, %v", out, err)
	}

	// None of the above consumed the claim: a text .go match delivers.
	writeToolHierarchyFile(t, filepath.Join(root, "src", "main.go"), "package main\n")
	out, err = glob("**/*.go", root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by binary/no-match/error globs: %q", out)
	}
}

func TestFileWriteToolHierarchyTriggerAndDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")

	write := func(content string) (string, error) {
		return (FileWriteTool{}).Execute(ctx, hierarchyJSONInput(t, FileWriteInput{Path: target, Content: content}))
	}
	out, err := write("package main\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Wrote ") {
		t.Fatalf("write confirmation line must stay verbatim first: %q", out)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected scoped rule appended on write: %q", out)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "package main\n" {
		t.Fatalf("hierarchy append must not leak into the written file: %q", data)
	}

	out2, err := write("package main // v2\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out2, "Wrote ") || strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}
}

func TestFileWriteToolHierarchyNoTriggerOnBinaryOrError(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")

	write := func(path, content string) (string, error) {
		return (FileWriteTool{}).Execute(ctx, hierarchyJSONInput(t, FileWriteInput{Path: path, Content: content}))
	}

	out, err := write(target, "\x00\x01binary-not-text")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Wrote ") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("binary write must succeed without triggering: %q", out)
	}
	if _, err := write(filepath.Join(t.TempDir(), "main.go"), "package main\n"); err == nil {
		t.Fatal("outside-root write: expected error")
	}

	out, err = write(target, "package main\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by binary/error writes: %q", out)
	}
}

func TestFileWriteToolHierarchyAppendBounded(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeToolHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"),
		"---\npaths: [\"**/*.go\"]\n---\n"+strings.Repeat("BOUND-MARKER-LINE\n", 4000))
	ctx := hierarchyTestCtx(root, hierarchyClaimFunc())

	out, err := (FileWriteTool{}).Execute(ctx, hierarchyJSONInput(t, FileWriteInput{
		Path:    filepath.Join(root, "src", "main.go"),
		Content: "package main\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Wrote ") || !strings.Contains(out, "BOUND-MARKER-LINE") {
		t.Fatalf("expected bounded hierarchy append after the confirmation: %q", out[:min(len(out), 200)])
	}
	// One-line confirmation + separators + at most the shared hierarchy
	// budget (plus its truncation marker line), however large the rule is.
	if limit := (32 << 10) + 1024; len(out) > limit {
		t.Fatalf("hierarchy append not bounded: %d bytes (limit %d)", len(out), limit)
	}
}

func TestFileEditToolHierarchyTriggerAndDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main // old\n")

	edit := func(path, oldStr, newStr string) (string, error) {
		return (FileEditTool{}).Execute(ctx, hierarchyJSONInput(t, FileEditInput{
			Path: path, OldStr: oldStr, NewStr: &newStr,
		}))
	}
	out, err := edit(target, "old", "new")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Edited ") {
		t.Fatalf("edit confirmation line must stay verbatim first: %q", out)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected scoped rule appended on edit: %q", out)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "package main // new\n" {
		t.Fatalf("hierarchy append must not leak into the edited file: %q", data)
	}

	out2, err := edit(target, "new", "newer")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out2, "Edited ") || strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}
}

func TestFileEditToolHierarchyNoTriggerOnBinaryOrError(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	binTarget := filepath.Join(root, "src", "bin.go")
	if err := os.MkdirAll(filepath.Dir(binTarget), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binTarget, []byte("bin\x00old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	textTarget := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, textTarget, "hello\n")

	edit := func(path, oldStr, newStr string) (string, error) {
		return (FileEditTool{}).Execute(ctx, hierarchyJSONInput(t, FileEditInput{
			Path: path, OldStr: oldStr, NewStr: &newStr,
		}))
	}

	out, err := edit(binTarget, "old", "new")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Edited ") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("binary edit must succeed without triggering: %q", out)
	}
	if out, err := edit(textTarget, "missing", "x"); err == nil || out != "" {
		t.Fatalf("missing old_str edit: got %q, %v", out, err)
	}

	out, err = edit(textTarget, "hello", "world")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by binary/error edits: %q", out)
	}
}

func TestMultiEditToolHierarchyTriggerAndDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main // old\n")

	apply := func(oldStr, newStr string) (string, error) {
		return (MultiEditTool{}).Execute(ctx, hierarchyJSONInput(t, map[string]any{
			"file_path": target,
			"edits":     []map[string]any{{"old_string": oldStr, "new_string": newStr}},
		}))
	}

	out, err := apply("absent", "x")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "No edits applied") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("no-op multiedit must not trigger: %q", out)
	}

	out, err = apply("old", "new")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Applied 1/1") || !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected confirmation plus scoped rule on multiedit: %q", out)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "package main // new\n" {
		t.Fatalf("hierarchy append must not leak into the edited file: %q", data)
	}

	out2, err := apply("new", "newer")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}
}

// TestHierarchyTriggersCrossToolDedup proves Grep/Glob/Write/Read share the
// one per-session claim: whichever tool accesses the file first delivers
// the instruction file, and no later tool re-delivers it.
func TestHierarchyTriggersCrossToolDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main\n// needle-cross\n")

	out, err := (GrepTool{}).Execute(ctx, hierarchyJSONInput(t, GrepInput{Path: root, Pattern: "needle-cross"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("grep should deliver first: %q", out)
	}

	out, err = (FileWriteTool{}).Execute(ctx, hierarchyJSONInput(t, FileWriteInput{Path: target, Content: "package main\n// needle-cross\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Wrote ") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("write must not re-deliver a grep-claimed file: %q", out)
	}

	out, err = (GlobTool{}).Execute(ctx, hierarchyJSONInput(t, GlobInput{Pattern: "**/*.go", Path: root}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "main.go") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("glob must not re-deliver a grep-claimed file: %q", out)
	}

	out, err = (FileReadTool{}).Execute(ctx, hierarchyJSONInput(t, map[string]string{"path": target}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "needle-cross") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("read must not re-deliver a grep-claimed file: %q", out)
	}
}
