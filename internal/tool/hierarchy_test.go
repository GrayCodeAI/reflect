package tool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/config"
)

// fakeHierarchyClaimer mirrors the engine ToolService dedup rule (full
// delivery, or partial delivery at/above the threshold, marks a file
// delivered) with an unlimited session budget, so hierarchy hook tests
// exercise the reserve/settle plumbing without an engine import.
type fakeHierarchyClaimer struct {
	seen     map[string]bool
	reserved map[string]int // path -> candidateBytes
}

func newFakeHierarchyClaimer() *fakeHierarchyClaimer {
	return &fakeHierarchyClaimer{
		seen:     make(map[string]bool),
		reserved: make(map[string]int),
	}
}

func (f *fakeHierarchyClaimer) ClaimHierarchyInstruction(path string, candidateBytes int) (int, bool) {
	if candidateBytes <= 0 || f.seen[path] {
		return 0, false
	}
	if _, inFlight := f.reserved[path]; inFlight {
		return 0, false
	}
	f.reserved[path] = candidateBytes
	return candidateBytes, true
}

func (f *fakeHierarchyClaimer) SettleHierarchyInstruction(path string, deliveredBytes int) {
	candidate, ok := f.reserved[path]
	if !ok {
		return
	}
	delete(f.reserved, path)
	if deliveredBytes >= candidate || deliveredBytes >= config.HierarchyPartialClaimThresholdBytes {
		f.seen[path] = true
	}
}

func hierarchyTestCtx(root string, claim HierarchyClaimer) context.Context {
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

	ctx := hierarchyTestCtx(root, newFakeHierarchyClaimer())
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

func hierarchyClaimFunc() HierarchyClaimer {
	return newFakeHierarchyClaimer()
}

// stubPeekerClaimer wraps the fake claimer with a HierarchyBudgetPeeker
// reporting a fixed remaining budget, recording claim calls so tests can
// prove collection/claiming was skipped entirely when exhausted.
type stubPeekerClaimer struct {
	inner      *fakeHierarchyClaimer
	remaining  int
	claimCalls int
}

func (s *stubPeekerClaimer) ClaimHierarchyInstruction(path string, candidateBytes int) (int, bool) {
	s.claimCalls++
	return s.inner.ClaimHierarchyInstruction(path, candidateBytes)
}

func (s *stubPeekerClaimer) SettleHierarchyInstruction(path string, deliveredBytes int) {
	s.inner.SettleHierarchyInstruction(path, deliveredBytes)
}

func (s *stubPeekerClaimer) HierarchyBudgetStatus() (deliveredBytes, budgetBytes, remainingBytes, deliveredFiles int) {
	return 0, 1000, s.remaining, 0
}

var _ HierarchyBudgetPeeker = (*stubPeekerClaimer)(nil)

// TestHierarchyExhaustedPeekerSkipsCollection: with 0 remaining, the
// peeker short-circuits before candidate collection — no hierarchy text
// is appended and the claimer never sees a claim.
func TestHierarchyExhaustedPeekerSkipsCollection(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeToolHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"),
		"---\npaths: [\"**/*.go\"]\n---\nGO-RULE-MARKER\n")
	writeToolHierarchyFile(t, filepath.Join(root, "src", "main.go"), "package main\n")

	claimer := &stubPeekerClaimer{inner: newFakeHierarchyClaimer(), remaining: 0}
	ctx := hierarchyTestCtx(root, claimer)
	input := json.RawMessage(`{"path":"` + filepath.Join(root, "src", "main.go") + `"}`)
	out, err := (FileReadTool{}).Execute(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "package main") {
		t.Fatalf("file content missing: %q", out)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("exhausted budget must suppress hierarchy delivery: %q", out)
	}
	if claimer.claimCalls != 0 {
		t.Fatalf("exhausted peeker must skip collection entirely: claimCalls=%d, want 0", claimer.claimCalls)
	}
}

// TestHierarchyPeekerWithRemainingDelivers: a peeker reporting budget
// left proceeds through the normal collect/claim/settle flow.
func TestHierarchyPeekerWithRemainingDelivers(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeToolHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"),
		"---\npaths: [\"**/*.go\"]\n---\nGO-RULE-MARKER\n")
	writeToolHierarchyFile(t, filepath.Join(root, "src", "main.go"), "package main\n")

	claimer := &stubPeekerClaimer{inner: newFakeHierarchyClaimer(), remaining: 1000}
	ctx := hierarchyTestCtx(root, claimer)
	input := json.RawMessage(`{"path":"` + filepath.Join(root, "src", "main.go") + `"}`)
	out, err := (FileReadTool{}).Execute(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("peeker with remaining budget must deliver: %q", out)
	}
	if claimer.claimCalls == 0 {
		t.Fatal("peeker with remaining budget must go through claiming")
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

// --- Remaining tools (improve-batch-d): LS, SmartRead, CodeSearch,
// StructuredEdit, Outline. Each verdict (plain-text result, no structured
// consumer) is documented in docs/plans/top20-improve-batch-d.md. ---

func TestLSHierarchyTriggerDedupAndSkips(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	src := filepath.Join(root, "src")
	writeToolHierarchyFile(t, filepath.Join(src, "main.go"), "package main\n")
	writeToolHierarchyFile(t, filepath.Join(src, "other.go"), "package main\n")

	ls := func(c context.Context, dir string, ignore []string) (string, error) {
		return (LSTool{}).Execute(c, hierarchyJSONInput(t, LSInput{Path: dir, Ignore: ignore}))
	}
	out, err := ls(ctx, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "main.go") || !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected listing plus scoped rule on text LS: %q", out)
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Fatalf("rule applicable to two listed files must append once per call, got %d: %q", n, out)
	}
	out2, err := ls(ctx, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2, "main.go") || strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}

	// Fresh session: empty listing, binary-only listing, ignored-only
	// listing, and an error must not consume the claim.
	rootB, ctxB := setupHierarchyTriggerRoot(t)
	srcB := filepath.Join(rootB, "src")
	if err := os.MkdirAll(srcB, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err = ls(ctxB, srcB, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "no entries") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("empty LS must not trigger: %q", out)
	}
	if err := os.WriteFile(filepath.Join(srcB, "blob.go"), []byte("\x7fELF\x00blob"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = ls(ctxB, srcB, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "blob.go") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("binary-only LS must list without triggering: %q", out)
	}
	if out, err := ls(ctxB, t.TempDir(), nil); err == nil || out != "" {
		t.Fatalf("outside-root LS: got %q, %v", out, err)
	}
	// Ignored entries never trigger: ignore the only text file.
	writeToolHierarchyFile(t, filepath.Join(srcB, "main.go"), "package main\n")
	out, err = ls(ctxB, srcB, []string{"main.go", "blob.go"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("ignored-only LS must not trigger: %q", out)
	}
	// None of the above consumed the claim: a plain text listing delivers.
	out, err = ls(ctxB, srcB, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by empty/binary/error/ignored LS: %q", out)
	}
}

func TestSmartReadHierarchyTriggerDedupAndSkips(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main\n// needle-smart\n")

	read := func(c context.Context, in SmartReaderInput) (string, error) {
		return NewSmartReaderTool().Execute(c, hierarchyJSONInput(t, in))
	}
	out, err := read(ctx, SmartReaderInput{Path: target})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "needle-smart") || !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected content plus scoped rule on SmartRead: %q", out)
	}
	out2, err := read(ctx, SmartReaderInput{Path: target})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}

	// Range reads deliver through the same claim (fresh claim, same tree).
	ctxR := hierarchyTestCtx(root, hierarchyClaimFunc())
	outR, err := read(ctxR, SmartReaderInput{Path: target, StartLine: 1, EndLine: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outR, "GO-RULE-MARKER") {
		t.Fatalf("expected scoped rule on SmartRead range: %q", outR)
	}

	// Fresh session: missing-file error, binary full read (error), and
	// binary range read (success, binary) must not consume the claim.
	rootB, ctxB := setupHierarchyTriggerRoot(t)
	binTarget := filepath.Join(rootB, "src", "blob.go")
	if err := os.MkdirAll(filepath.Dir(binTarget), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binTarget, []byte{0x00, 0x01, 0x02, 0x03, 0x00, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	textTarget := filepath.Join(rootB, "src", "main.go")
	writeToolHierarchyFile(t, textTarget, "package main\n// needle-smart-b\n")

	if out, err := read(ctxB, SmartReaderInput{Path: filepath.Join(rootB, "src", "missing.go")}); err == nil || out != "" {
		t.Fatalf("missing-file SmartRead: got %q, %v", out, err)
	}
	if out, err := read(ctxB, SmartReaderInput{Path: binTarget}); err == nil || out != "" {
		t.Fatalf("binary SmartRead must error: got %q, %v", out, err)
	}
	outB, err := read(ctxB, SmartReaderInput{Path: binTarget, StartLine: 1, EndLine: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outB, "GO-RULE-MARKER") {
		t.Fatalf("binary range SmartRead must not trigger: %q", outB)
	}
	outB, err = read(ctxB, SmartReaderInput{Path: textTarget})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outB, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by error/binary SmartReads: %q", outB)
	}
}

func TestCodeSearchHierarchyTriggerDedupAndSkips(t *testing.T) {
	root, _ := setupHierarchyTriggerRoot(t)
	mainGo := filepath.Join(root, "src", "main.go")
	otherGo := filepath.Join(root, "src", "other.go")
	writeToolHierarchyFile(t, mainGo, "package main\n")
	writeToolHierarchyFile(t, otherGo, "package main\n")

	var fn func(ctx context.Context, query string, limit int) ([]CodeSearchResult, error)
	tc := &ToolContext{
		WorkingDir:         root,
		AllowedDirectories: []string{root},
		HierarchyClaim:     hierarchyClaimFunc(),
		CodeSearchFn: func(c context.Context, q string, l int) ([]CodeSearchResult, error) {
			return fn(c, q, l)
		},
	}
	ctx := WithToolContext(context.Background(), tc)
	search := func(in CodeSearchInput) (string, error) {
		return (CodeSearchTool{}).Execute(ctx, hierarchyJSONInput(t, in))
	}
	textResults := []CodeSearchResult{
		{Path: mainGo, StartLine: 1, EndLine: 1, Content: "package main // needle-cs", Language: "go"},
		{Path: otherGo, StartLine: 1, EndLine: 1, Content: "package main // needle-cs", Language: "go"},
	}
	fn = func(context.Context, string, int) ([]CodeSearchResult, error) { return textResults, nil }

	out, err := search(CodeSearchInput{Query: "needle-cs"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "needle-cs") || !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected snippets plus scoped rule on CodeSearch: %q", out)
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Fatalf("rule applicable to two result files must append once per call, got %d: %q", n, out)
	}
	out2, err := search(CodeSearchInput{Query: "needle-cs"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}

	// Fresh session: unavailable, error, empty, binary-snippet, and
	// language-filtered-out results must not consume the claim.
	rootB, _ := setupHierarchyTriggerRoot(t)
	mainB := filepath.Join(rootB, "src", "main.go")
	writeToolHierarchyFile(t, mainB, "package main\n")
	tcB := &ToolContext{
		WorkingDir:         rootB,
		AllowedDirectories: []string{rootB},
		HierarchyClaim:     hierarchyClaimFunc(),
		// CodeSearchFn nil: unavailable must not trigger.
	}
	ctxB := WithToolContext(context.Background(), tcB)
	searchB := func(in CodeSearchInput) (string, error) {
		return (CodeSearchTool{}).Execute(ctxB, hierarchyJSONInput(t, in))
	}
	out, err = searchB(CodeSearchInput{Query: "needle-cs"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "not available") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("unavailable CodeSearch must not trigger: %q", out)
	}
	var errFn = func(context.Context, string, int) ([]CodeSearchResult, error) {
		return nil, errors.New("code search boom")
	}
	tcB.CodeSearchFn = errFn
	if out, err := searchB(CodeSearchInput{Query: "needle-cs"}); err == nil || out != "" {
		t.Fatalf("error CodeSearch: got %q, %v", out, err)
	}
	tcB.CodeSearchFn = func(context.Context, string, int) ([]CodeSearchResult, error) { return nil, nil }
	out, err = searchB(CodeSearchInput{Query: "needle-cs"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("empty CodeSearch must not trigger: %q", out)
	}
	tcB.CodeSearchFn = func(context.Context, string, int) ([]CodeSearchResult, error) {
		return []CodeSearchResult{{Path: mainB, StartLine: 1, EndLine: 1, Content: "\x00\x01binary-snippet", Language: "go"}}, nil
	}
	out, err = searchB(CodeSearchInput{Query: "needle-cs"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("binary-snippet CodeSearch must not trigger: %q", out)
	}
	tcB.CodeSearchFn = func(context.Context, string, int) ([]CodeSearchResult, error) {
		return []CodeSearchResult{{Path: mainB, StartLine: 1, EndLine: 1, Content: "package main // needle-cs", Language: "go"}}, nil
	}
	out, err = searchB(CodeSearchInput{Query: "needle-cs", Language: "python"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("language-filtered CodeSearch must not trigger: %q", out)
	}
	out, err = searchB(CodeSearchInput{Query: "needle-cs"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by unavailable/error/empty/binary/filtered CodeSearches: %q", out)
	}
}

func TestStructuredEditHierarchyTriggerDedupAndSkips(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main // old\n")

	edit := func(c context.Context, path, search, replace string) (string, error) {
		return (StructuredEditTool{}).Execute(c, hierarchyJSONInput(t, StructuredEditInput{
			Path:   path,
			Blocks: []searchReplaceBlock{{Search: search, Replace: replace}},
		}))
	}
	// No-match error must not consume the claim.
	if out, err := edit(ctx, target, "absent", "x"); err == nil || out != "" {
		t.Fatalf("no-match StructuredEdit: got %q, %v", out, err)
	}
	out, err := edit(ctx, target, "old", "new")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Applied 1 block(s) to ") || !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected confirmation plus scoped rule on StructuredEdit: %q", out)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "package main // new\n" {
		t.Fatalf("hierarchy append must not leak into the edited file: %q", data)
	}
	out2, err := edit(ctx, target, "new", "newer")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}

	// Fresh session: a successful edit whose result is binary succeeds
	// without triggering, and leaves the claim for a later text edit.
	rootB, ctxB := setupHierarchyTriggerRoot(t)
	binTarget := filepath.Join(rootB, "src", "bin.go")
	if err := os.MkdirAll(filepath.Dir(binTarget), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binTarget, []byte("bin\x00old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = edit(ctxB, binTarget, "old", "new")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Applied 1 block(s) to ") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("binary StructuredEdit must succeed without triggering: %q", out)
	}
	textTarget := filepath.Join(rootB, "src", "main.go")
	writeToolHierarchyFile(t, textTarget, "package main // old\n")
	out, err = edit(ctxB, textTarget, "old", "new")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by binary/no-match StructuredEdits: %q", out)
	}
}

func TestOutlineHierarchyTriggerDedupAndSkips(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main\nfunc Hello() {}\n")

	out, err := (OutlineTool{}).Execute(ctx, hierarchyJSONInput(t, OutlineInput{FilePath: target}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "func Hello") || !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected outline plus scoped rule on text Outline: %q", out)
	}
	out2, err := (OutlineTool{}).Execute(ctx, hierarchyJSONInput(t, OutlineInput{FilePath: target}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}

	// Multi-file outline in a fresh session appends exactly once.
	ctxM := hierarchyTestCtx(root, hierarchyClaimFunc())
	other := filepath.Join(root, "src", "other.go")
	writeToolHierarchyFile(t, other, "package main\nfunc Other() {}\n")
	outM, err := (OutlineTool{}).Execute(ctxM, hierarchyJSONInput(t, OutlineInput{FilePaths: []string{target, other}}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outM, "func Hello") || !strings.Contains(outM, "func Other") {
		t.Fatalf("multi-file outline missing sections: %q", outM)
	}
	if n := strings.Count(outM, "GO-RULE-MARKER"); n != 1 {
		t.Fatalf("rule applicable to two outlined files must append once per call, got %d: %q", n, outM)
	}

	// Fresh session: embedded-error (missing file) and binary results
	// must not consume the claim.
	rootB, ctxB := setupHierarchyTriggerRoot(t)
	binTarget := filepath.Join(rootB, "src", "blob.go")
	if err := os.MkdirAll(filepath.Dir(binTarget), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binTarget, []byte("\x00\x01func Ping() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	textTarget := filepath.Join(rootB, "src", "main.go")
	writeToolHierarchyFile(t, textTarget, "package main\nfunc HelloB() {}\n")

	outE, err := (OutlineTool{}).Execute(ctxB, hierarchyJSONInput(t, OutlineInput{FilePath: filepath.Join(rootB, "src", "missing.go")}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outE, "error:") || strings.Contains(outE, "GO-RULE-MARKER") {
		t.Fatalf("missing-file Outline (embedded error) must not trigger: %q", outE)
	}
	outBin, err := (OutlineTool{}).Execute(ctxB, hierarchyJSONInput(t, OutlineInput{FilePath: binTarget}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outBin, "GO-RULE-MARKER") {
		t.Fatalf("binary Outline must not trigger: %q", outBin)
	}
	// Outside-root error return likewise never reaches the hook.
	if _, err := (OutlineTool{}).Execute(ctxB, hierarchyJSONInput(t, OutlineInput{FilePath: filepath.Join(t.TempDir(), "x.go")})); err == nil {
		t.Fatal("outside-root Outline: expected error")
	}
	outOK, err := (OutlineTool{}).Execute(ctxB, hierarchyJSONInput(t, OutlineInput{FilePath: textTarget}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outOK, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by embedded-error/binary/error Outlines: %q", outOK)
	}
}

// TestHierarchyTriggersRemainingToolsCrossDedup proves the remaining tools
// share the one per-session claim with the original six: LS delivers
// first, and SmartRead/CodeSearch/StructuredEdit/Outline do not re-deliver.
func TestHierarchyTriggersRemainingToolsCrossDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main\nfunc Cross() {}\n")

	out, err := (LSTool{}).Execute(ctx, hierarchyJSONInput(t, LSInput{Path: filepath.Join(root, "src")}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("LS should deliver first: %q", out)
	}
	out, err = NewSmartReaderTool().Execute(ctx, hierarchyJSONInput(t, SmartReaderInput{Path: target}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("SmartRead must not re-deliver an LS-claimed file: %q", out)
	}
	out, err = (OutlineTool{}).Execute(ctx, hierarchyJSONInput(t, OutlineInput{FilePath: target}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("Outline must not re-deliver an LS-claimed file: %q", out)
	}
	out, err = (StructuredEditTool{}).Execute(ctx, hierarchyJSONInput(t, StructuredEditInput{
		Path:   target,
		Blocks: []searchReplaceBlock{{Search: "Cross", Replace: "Crossed"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("StructuredEdit must not re-deliver an LS-claimed file: %q", out)
	}
}

// TestHierarchyTruncatedAwayAndStubRedeliver proves the bytes-aware claim
// through a real tool: six ~7.5 KiB scoped rules overflow the 32 KiB
// per-call budget on the first Read, so rule E is only stub-delivered
// (its marker line is at the start of the block, well inside the stub)
// and rule F is truncated away entirely (0 bytes). Neither may burn its
// claim: the second Read re-delivers E in full and delivers F for the
// first time, while fully delivered rules A-D never reappear.
func TestHierarchyTruncatedAwayAndStubRedeliver(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		writeToolHierarchyFile(t, filepath.Join(root, ".reflect", "rules", name+".md"),
			"---\npaths: [\"**/*.go\"]\n---\nRULE-"+strings.ToUpper(name)+"-MARKER\n"+strings.Repeat(name, 7400))
	}
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main\n")
	ctx := hierarchyTestCtx(root, newFakeHierarchyClaimer())
	input := hierarchyJSONInput(t, map[string]string{"path": target})

	out1, err := (FileReadTool{}).Execute(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	// Per-call cap still applies: the append is one 32 KiB budget, so the
	// first Read cannot contain all six rules.
	if !strings.Contains(out1, "RULE-A-MARKER") {
		t.Fatalf("first read must deliver rule A: %q", out1[:min(len(out1), 200)])
	}
	if !strings.Contains(out1, "RULE-E-MARKER") {
		t.Fatalf("first read must stub-deliver rule E (marker at block start): %q", out1[:min(len(out1), 200)])
	}
	if strings.Contains(out1, "RULE-F-MARKER") {
		t.Fatalf("first read must truncate rule F away entirely: %q", out1)
	}
	if idx := strings.Index(out1, "RULE-E-MARKER"); idx < 0 || idx > (32<<10) {
		t.Fatalf("rule E stub must land inside the per-call budget, index %d", idx)
	}

	out2, err := (FileReadTool{}).Execute(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "RULE-A-MARKER") {
		t.Fatalf("fully delivered rule A must not re-deliver: %q", out2)
	}
	if !strings.Contains(out2, "RULE-E-MARKER") {
		t.Fatalf("stub-delivered rule E must re-deliver in full (claim not burned): %q", out2)
	}
	if !strings.Contains(out2, "RULE-F-MARKER") {
		t.Fatalf("truncated-away rule F must deliver on the next call (claim not burned): %q", out2)
	}

	out3, err := (FileReadTool{}).Execute(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"RULE-E-MARKER", "RULE-F-MARKER"} {
		if strings.Contains(out3, marker) {
			t.Fatalf("%s must be deduped after full delivery: %q", marker, out3)
		}
	}
}
