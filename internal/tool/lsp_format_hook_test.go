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

func TestStructuredEditLSPFormatAppliedNoteAndHierarchyOnce(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main // old\n")
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "1")
	var calls []string
	stubLSPFormat(t, func(_ context.Context, path string) (bool, error) {
		calls = append(calls, path)
		return true, nil
	})

	out, err := (StructuredEditTool{}).Execute(ctx, hierarchyJSONInput(t, StructuredEditInput{
		Path:   target,
		Blocks: []searchReplaceBlock{{Search: "old", Replace: "new"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "LSP formatting applied to "+target) {
		t.Errorf("expected formatting note in %q", out)
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Errorf("hierarchy marker must still deliver exactly once, got %d in %q", n, out)
	}
	if len(calls) != 1 || calls[0] != target {
		t.Errorf("formatter calls = %v, want [%s]", calls, target)
	}
	if data, _ := os.ReadFile(target); string(data) != "package main // new\n" {
		t.Errorf("edited file = %q, want the StructuredEdit result", data)
	}
}

func TestStructuredEditLSPFormatFailureIsNonFatalWarning(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "a.go")
	if err := os.WriteFile(target, []byte("package main // old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "on")
	stubLSPFormat(t, func(context.Context, string) (bool, error) { return false, errors.New("server exploded") })

	out, err := (StructuredEditTool{}).Execute(testCtx(), hierarchyJSONInput(t, StructuredEditInput{
		Path:   target,
		Blocks: []searchReplaceBlock{{Search: "old", Replace: "new"}},
	}))
	if err != nil {
		t.Fatalf("format failure must not fail the edit: %v", err)
	}
	if !strings.Contains(out, "format-on-edit warning") || !strings.Contains(out, "server exploded") {
		t.Errorf("expected warning note in %q", out)
	}
	if data, _ := os.ReadFile(target); string(data) != "package main // new\n" {
		t.Errorf("edited file = %q, want the edit to land despite format failure", data)
	}
}

func TestStructuredEditLSPFormatDefaultOffIsSilent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "a.go")
	if err := os.WriteFile(target, []byte("package main // old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "")
	called := false
	stubLSPFormat(t, func(context.Context, string) (bool, error) { called = true; return true, nil })

	out, err := (StructuredEditTool{}).Execute(testCtx(), hierarchyJSONInput(t, StructuredEditInput{
		Path:   target,
		Blocks: []searchReplaceBlock{{Search: "old", Replace: "new"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("default-off must not invoke the formatter")
	}
	if strings.Contains(out, "LSP formatting") || strings.Contains(out, "format-on-edit warning") {
		t.Errorf("default-off must be silent, got %q", out)
	}
}

func TestPatchLSPFormatAppliedAggregatedNoteAndHierarchyOnce(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	mainGo := filepath.Join(root, "src", "main.go")
	otherGo := filepath.Join(root, "src", "other.go")
	writeToolHierarchyFile(t, mainGo, "package main\n// old\n")
	writeToolHierarchyFile(t, otherGo, "package other\n// old\n")
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "1")
	var calls []string
	stubLSPFormat(t, func(_ context.Context, path string) (bool, error) {
		calls = append(calls, path)
		return true, nil
	})

	patch := "*** Begin Patch\n" +
		"*** Update File: " + mainGo + "\n@@@ package main @@@\n- // old\n+ // new\n@@@ @@@\n" +
		"*** Update File: " + otherGo + "\n@@@ package other @@@\n- // old\n+ // new\n@@@ @@@\n" +
		"*** End Patch"
	out, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t, patch))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Successfully applied patch to 2 file(s): ") {
		t.Fatalf("patch confirmation must stay first: %q", out)
	}
	if n := strings.Count(out, "LSP formatting applied"); n != 2 {
		t.Errorf("expected one formatting note per patched file, got %d in %q", n, out)
	}
	for _, want := range []string{"LSP formatting applied to " + mainGo, "LSP formatting applied to " + otherGo} {
		if !strings.Contains(out, want) {
			t.Errorf("aggregated note missing %q in %q", want, out)
		}
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Errorf("hierarchy marker must still deliver exactly once, got %d in %q", n, out)
	}
	if strings.Join(calls, ",") != strings.Join([]string{mainGo, otherGo}, ",") {
		t.Errorf("formatter calls = %v, want both patched files in order", calls)
	}
}

func TestPatchLSPFormatFailureIsNonFatalAndSkipsDeleted(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	mainGo := filepath.Join(root, "src", "main.go")
	deleteGo := filepath.Join(root, "src", "gone.go")
	writeToolHierarchyFile(t, mainGo, "package main\n// old\n")
	writeToolHierarchyFile(t, deleteGo, "package gone\n")
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "on")
	var calls []string
	stubLSPFormat(t, func(_ context.Context, path string) (bool, error) {
		calls = append(calls, path)
		return false, errors.New("boom")
	})

	patch := "*** Begin Patch\n" +
		"*** Update File: " + mainGo + "\n@@@ package main @@@\n- // old\n+ // new\n@@@ @@@\n" +
		"*** Delete File: " + deleteGo + "\n" +
		"*** End Patch"
	out, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t, patch))
	if err != nil {
		t.Fatalf("format failure must not fail the patch: %v", err)
	}
	if !strings.Contains(out, "format-on-edit warning") || !strings.Contains(out, "boom") {
		t.Errorf("expected warning note in %q", out)
	}
	if len(calls) != 1 || calls[0] != mainGo {
		t.Errorf("formatter calls = %v, want only the surviving file [%s] (deleted skipped)", calls, mainGo)
	}
	if data, _ := os.ReadFile(mainGo); string(data) != "package main\n// new\n" {
		t.Errorf("patched file = %q, want the patch to land despite format failure", data)
	}
	if _, err := os.Stat(deleteGo); !os.IsNotExist(err) {
		t.Errorf("deleted file must stay deleted, stat err=%v", err)
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Errorf("hierarchy marker must still deliver exactly once, got %d in %q", n, out)
	}
}

func TestPatchLSPFormatDefaultOffIsSilent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "main.go")
	writeToolHierarchyFile(t, target, "package main\n// old\n")
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "")
	called := false
	stubLSPFormat(t, func(context.Context, string) (bool, error) { called = true; return true, nil })

	out, err := (PatchTool{}).Execute(testCtx(), guardedPatchInput(t,
		guardedUpdatePatch(target, "package main", "// old", "// new", "")))
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("default-off must not invoke the formatter")
	}
	if strings.Contains(out, "LSP formatting") || strings.Contains(out, "format-on-edit warning") {
		t.Errorf("default-off must be silent, got %q", out)
	}
}

func TestSmartCreateLSPFormatAppliedNoteAndHierarchyOnce(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	target := filepath.Join(root, "src", "new.go")
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "1")
	var calls []string
	stubLSPFormat(t, func(_ context.Context, path string) (bool, error) {
		calls = append(calls, path)
		return true, nil
	})

	tool := &SmartCreateTool{Creator: NewSmartCreator(root)}
	out, err := tool.Execute(ctx, hierarchyJSONInput(t, SmartCreateInput{Path: target}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "LSP formatting applied to "+target) {
		t.Errorf("expected formatting note in %q", out)
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Errorf("hierarchy marker must still deliver exactly once, got %d in %q", n, out)
	}
	if len(calls) != 1 || calls[0] != target {
		t.Errorf("formatter calls = %v, want [%s]", calls, target)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("created file must exist: %v", err)
	}
}

func TestSmartCreateLSPFormatFailureIsNonFatalWarning(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "new.go")
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "on")
	stubLSPFormat(t, func(context.Context, string) (bool, error) { return false, errors.New("nope") })

	tool := &SmartCreateTool{Creator: NewSmartCreator(dir)}
	out, err := tool.Execute(testCtx(), hierarchyJSONInput(t, SmartCreateInput{Path: target}))
	if err != nil {
		t.Fatalf("format failure must not fail the create: %v", err)
	}
	if !strings.Contains(out, "format-on-edit warning") || !strings.Contains(out, "nope") {
		t.Errorf("expected warning note in %q", out)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("created file must exist despite format failure: %v", err)
	}
}

func TestSmartCreateLSPFormatDefaultOffIsSilent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "new.go")
	t.Setenv("REFLECT_LSP_FORMAT_ON_EDIT", "")
	called := false
	stubLSPFormat(t, func(context.Context, string) (bool, error) { called = true; return true, nil })

	tool := &SmartCreateTool{Creator: NewSmartCreator(dir)}
	out, err := tool.Execute(testCtx(), hierarchyJSONInput(t, SmartCreateInput{Path: target}))
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("default-off must not invoke the formatter")
	}
	if strings.Contains(out, "LSP formatting") || strings.Contains(out, "format-on-edit warning") {
		t.Errorf("default-off must be silent, got %q", out)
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
