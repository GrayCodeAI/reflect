package tool

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/hunkreview"
)

// --- guarded-write routing tests for Patch/SmartCreate -------------------
// These prove the audit4 candidate-1 fix: Patch and SmartCreate writes go
// through writeGuardedFile, so the ToolContext Before/AfterFileMutate hooks
// (wired to the real hunkreview tracker, exactly as the engine wires them)
// capture true baselines per written file, and hierarchy instructions fire
// on successful text results only.

func guardedGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %s (%v)", args, out, err)
	}
}

func guardedRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	guardedGit(t, dir, "init")
	guardedGit(t, dir, "config", "user.email", "test@test.com")
	guardedGit(t, dir, "config", "user.name", "Test")
	return dir
}

func guardedCommit(t *testing.T, root string) {
	t.Helper()
	guardedGit(t, root, "add", ".")
	guardedGit(t, root, "commit", "-m", "initial")
}

// guardedTrackerCtx returns a context wired to a real hunkreview tracker
// the way engine.ToolService wires it: hooks feed BeforeMutate/AfterMutate.
func guardedTrackerCtx(t *testing.T, root string, claim func(string) bool) (context.Context, *hunkreview.Tracker) {
	t.Helper()
	tr := hunkreview.NewTrackerWithShadow(root, "test-session", filepath.Join(t.TempDir(), "shadow"))
	if err := tr.BeginTurn(context.Background()); err != nil {
		t.Fatal(err)
	}
	tc := &ToolContext{
		WorkingDir:         root,
		AllowedDirectories: []string{root},
		HierarchyClaim:     claim,
		BeforeFileMutate:   tr.BeforeMutate,
		AfterFileMutate:    tr.AfterMutate,
	}
	return WithToolContext(context.Background(), tc), tr
}

func guardedShadowPath(tr *hunkreview.Tracker, kind, rel string) string {
	return filepath.Join(tr.ShadowRoot(), "turn-1", kind, filepath.FromSlash(rel))
}

func guardedPatchInput(t *testing.T, patch string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]string{"patch": patch})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func guardedUpdatePatch(path, before, oldLine, newLine, after string) string {
	return "*** Begin Patch\n" +
		"*** Update File: " + path + "\n" +
		"@@@ " + before + " @@@\n" +
		"- " + oldLine + "\n" +
		"+ " + newLine + "\n" +
		"@@@ " + after + " @@@\n" +
		"*** End Patch"
}

// TestPatchToolGuardedWriteCapturesTrueBaseline is the core P1-4 proof for
// Patch: the user edited line A before the turn, the agent patches line B
// during it. The tracker must hold the pre-agent baseline (user line
// intact), the post-write snapshot, and a hunk set containing only the
// agent's line.
func TestPatchToolGuardedWriteCapturesTrueBaseline(t *testing.T) {
	root := guardedRepo(t)
	target := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, target, "package main\n\n// line A original\n// line B original\n")
	guardedCommit(t, root)

	// User's pre-existing dirty edit before the turn starts.
	writeToolHierarchyFile(t, target, "package main\n\n// line A USER\n// line B original\n")

	ctx, tr := guardedTrackerCtx(t, root, hierarchyClaimFunc())
	out, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t,
		guardedUpdatePatch(target, "// line A USER", "// line B original", "// line B AGENT", "")))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Successfully applied patch to 1 file(s): ") {
		t.Fatalf("unexpected patch result: %q", out)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "package main\n\n// line A USER\n// line B AGENT\n" {
		t.Fatalf("patched file = %q", data)
	}

	if got := tr.AgentFiles(); len(got) != 1 || got[0] != "src/main.go" {
		t.Fatalf("agent files = %v, want [src/main.go]", got)
	}
	baseline, err := os.ReadFile(guardedShadowPath(tr, "baseline", "src/main.go"))
	if err != nil {
		t.Fatalf("baseline shadow copy missing: %v", err)
	}
	if string(baseline) != "package main\n\n// line A USER\n// line B original\n" {
		t.Fatalf("baseline = %q, want pre-agent (user) content", baseline)
	}
	after, err := os.ReadFile(guardedShadowPath(tr, "after", "src/main.go"))
	if err != nil {
		t.Fatalf("after shadow copy missing: %v", err)
	}
	if string(after) != string(data) {
		t.Fatalf("after snapshot = %q, want patched content %q", after, data)
	}

	hunks, err := tr.Hunks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(hunks) != 1 {
		t.Fatalf("agent hunks = %d (%+v), want exactly 1 (line B only)", len(hunks), hunks)
	}
	p := hunks[0].Patch
	if !strings.Contains(p, "+// line B AGENT") || !strings.Contains(p, "-// line B original") {
		t.Fatalf("agent hunk missing its own change: %q", p)
	}
	if strings.Contains(p, "-// line A") || strings.Contains(p, "+// line A USER") {
		t.Fatalf("agent hunk must not claim the user's line A edit: %q", p)
	}
}

// TestPatchToolGuardedMultiFileHooksPerFile proves one Patch updating,
// creating, and deleting files fires Before/After per written file with
// the resolved path, in patch order, seeing old content before and new
// content after — and that the tracker attributes all three.
func TestPatchToolGuardedMultiFileHooksPerFile(t *testing.T) {
	root := guardedRepo(t)
	updatePath := filepath.Join(root, "update.txt")
	deletePath := filepath.Join(root, "delete.txt")
	createPath := filepath.Join(root, "sub", "created.txt")
	writeToolHierarchyFile(t, updatePath, "alpha\nold\nomega\n")
	writeToolHierarchyFile(t, deletePath, "bye\n")
	guardedCommit(t, root)

	_, tr := guardedTrackerCtx(t, root, nil)
	var beforeOrder, afterOrder []string
	beforeContent := map[string]string{}
	afterContent := map[string]string{}
	readAt := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			return "<absent>"
		}
		return string(b)
	}
	ctx := WithToolContext(context.Background(), &ToolContext{
		WorkingDir:         root,
		AllowedDirectories: []string{root},
		BeforeFileMutate: func(p string) {
			beforeOrder = append(beforeOrder, p)
			beforeContent[p] = readAt(p)
			tr.BeforeMutate(p)
		},
		AfterFileMutate: func(p string) {
			afterOrder = append(afterOrder, p)
			afterContent[p] = readAt(p)
			tr.AfterMutate(p)
		},
	})

	patch := "*** Begin Patch\n" +
		"*** Create File: " + createPath + "\n" +
		"+ created line\n" +
		"*** Update File: " + updatePath + "\n" +
		"@@@ alpha @@@\n" +
		"- old\n" +
		"+ new\n" +
		"@@@ omega @@@\n" +
		"*** Delete File: " + deletePath + "\n" +
		"*** End Patch"
	out, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t, patch))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Successfully applied patch to 3 file(s): ") {
		t.Fatalf("unexpected patch result: %q", out)
	}

	wantOrder := []string{createPath, updatePath, deletePath}
	if strings.Join(beforeOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("before-hook order = %v, want patch order %v", beforeOrder, wantOrder)
	}
	if strings.Join(afterOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("after-hook order = %v, want patch order %v", afterOrder, wantOrder)
	}
	if beforeContent[createPath] != "<absent>" || afterContent[createPath] != "created line\n" {
		t.Fatalf("create hooks saw before=%q after=%q", beforeContent[createPath], afterContent[createPath])
	}
	if beforeContent[updatePath] != "alpha\nold\nomega\n" || afterContent[updatePath] != "alpha\nnew\nomega\n" {
		t.Fatalf("update hooks saw before=%q after=%q", beforeContent[updatePath], afterContent[updatePath])
	}
	if beforeContent[deletePath] != "bye\n" || afterContent[deletePath] != "<absent>" {
		t.Fatalf("delete hooks saw before=%q after=%q", beforeContent[deletePath], afterContent[deletePath])
	}
	if _, err := os.Stat(deletePath); !os.IsNotExist(err) {
		t.Fatalf("deleted file still present: %v", err)
	}

	if got := tr.AgentFiles(); strings.Join(got, ",") != "delete.txt,sub/created.txt,update.txt" {
		t.Fatalf("agent files = %v, want all three patch targets", got)
	}
	manifest := tr.Manifest()
	if len(manifest.AbsentBefore) != 1 || manifest.AbsentBefore[0] != "sub/created.txt" {
		t.Fatalf("absent-before = %v, want [sub/created.txt]", manifest.AbsentBefore)
	}
	if _, err := os.Stat(guardedShadowPath(tr, "baseline", "sub/created.txt")); !os.IsNotExist(err) {
		t.Fatalf("created file must have no baseline copy, stat err=%v", err)
	}
	if b, err := os.ReadFile(guardedShadowPath(tr, "baseline", "delete.txt")); err != nil || string(b) != "bye\n" {
		t.Fatalf("delete baseline = %q, %v", b, err)
	}

	hunks, err := tr.Hunks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byFile := map[string]string{}
	for _, h := range hunks {
		byFile[h.File] += h.Patch
	}
	if len(byFile) != 3 {
		t.Fatalf("hunk files = %v, want all three targets (%+v)", byFile, hunks)
	}
	if !strings.Contains(byFile["sub/created.txt"], "+created line") ||
		!strings.Contains(byFile["update.txt"], "+new") ||
		!strings.Contains(byFile["delete.txt"], "-bye") {
		t.Fatalf("hunks missing expected changes: %v", byFile)
	}
}

// TestPatchToolBadDiffCapturesNothing proves both error shapes — an
// unparseable patch and a hunk that matches nothing — capture no baseline,
// consume no claim, and leave the file untouched, with a later good patch
// in the same session still attributing correctly.
func TestPatchToolBadDiffCapturesNothing(t *testing.T) {
	root := guardedRepo(t)
	target := filepath.Join(root, "f.txt")
	writeToolHierarchyFile(t, target, "keep\nold\nend\n")
	guardedCommit(t, root)

	ctx, tr := guardedTrackerCtx(t, root, hierarchyClaimFunc())

	if _, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t, "not a patch")); err == nil {
		t.Fatal("unparseable patch: expected error")
	}
	// Parseable, but the old line is nowhere in the file.
	_, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t,
		guardedUpdatePatch(target, "keep", "missing-old-line", "x", "end")))
	if err == nil {
		t.Fatal("non-matching hunk: expected error")
	}
	if got := tr.AgentFiles(); len(got) != 0 {
		t.Fatalf("agent files = %v, want none after failed patches", got)
	}
	if _, err := os.Stat(guardedShadowPath(tr, "baseline", "f.txt")); !os.IsNotExist(err) {
		t.Fatalf("failed patch must not capture a baseline, stat err=%v", err)
	}
	if data, _ := os.ReadFile(target); string(data) != "keep\nold\nend\n" {
		t.Fatalf("failed patch changed the file: %q", data)
	}

	out, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t,
		guardedUpdatePatch(target, "keep", "old", "new", "end")))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Successfully applied patch") {
		t.Fatalf("good patch after failures: %q", out)
	}
	if got := tr.AgentFiles(); len(got) != 1 || got[0] != "f.txt" {
		t.Fatalf("agent files = %v, want [f.txt]", got)
	}
	if b, err := os.ReadFile(guardedShadowPath(tr, "baseline", "f.txt")); err != nil || string(b) != "keep\nold\nend\n" {
		t.Fatalf("baseline after recovery = %q, %v", b, err)
	}
}

// TestSmartCreateGuardedWriteCapturesBaseline proves SmartCreate creates
// are hook-captured: absent-before baseline, after snapshot equal to the
// templated file, and a creation hunk in the tracker.
func TestSmartCreateGuardedWriteCapturesBaseline(t *testing.T) {
	root := guardedRepo(t)
	writeToolHierarchyFile(t, filepath.Join(root, "seed.txt"), "seed\n")
	guardedCommit(t, root)

	ctx, tr := guardedTrackerCtx(t, root, nil)
	tool := &SmartCreateTool{Creator: NewSmartCreator(root)}
	target := filepath.Join(root, "src", "new.go")
	out, err := tool.Execute(ctx, hierarchyJSONInput(t, SmartCreateInput{Path: target}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Created file with boilerplate: ") {
		t.Fatalf("unexpected SmartCreate result: %q", out)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "package src") {
		t.Fatalf("created file = %q, want Go boilerplate", data)
	}
	if got := tr.AgentFiles(); len(got) != 1 || got[0] != "src/new.go" {
		t.Fatalf("agent files = %v, want [src/new.go]", got)
	}
	manifest := tr.Manifest()
	if len(manifest.AbsentBefore) != 1 || manifest.AbsentBefore[0] != "src/new.go" {
		t.Fatalf("absent-before = %v, want [src/new.go]", manifest.AbsentBefore)
	}
	after, err := os.ReadFile(guardedShadowPath(tr, "after", "src/new.go"))
	if err != nil {
		t.Fatalf("after shadow copy missing: %v", err)
	}
	if string(after) != string(data) {
		t.Fatalf("after snapshot = %q, want created content %q", after, data)
	}
	hunks, err := tr.Hunks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(hunks) != 1 || !strings.Contains(hunks[0].Patch, "+package src") {
		t.Fatalf("hunks = %+v, want one creation hunk", hunks)
	}
}

// TestSmartCreateErrorsCaptureNothing proves template-path failures
// (already-exists, nil creator) fire no hooks, attribute no file, and
// consume no hierarchy claim — a later good create still delivers.
func TestSmartCreateErrorsCaptureNothing(t *testing.T) {
	root := guardedRepo(t)
	writeToolHierarchyFile(t, filepath.Join(root, ".reflect", "rules", "go.md"),
		"---\npaths: [\"**/*.go\"]\n---\nGO-RULE-MARKER\n")
	existing := filepath.Join(root, "src", "existing.go")
	writeToolHierarchyFile(t, existing, "package src\n")
	guardedCommit(t, root)

	ctx, tr := guardedTrackerCtx(t, root, hierarchyClaimFunc())
	tool := &SmartCreateTool{Creator: NewSmartCreator(root)}

	if _, err := tool.Execute(ctx, hierarchyJSONInput(t, SmartCreateInput{Path: existing})); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Fatalf("already-exists create: err=%v, want already-exists error", err)
	}
	if _, err := (&SmartCreateTool{}).Execute(ctx, hierarchyJSONInput(t,
		SmartCreateInput{Path: filepath.Join(root, "src", "nocreator.go")})); err == nil ||
		!strings.Contains(err.Error(), "no creator") {
		t.Fatalf("nil-creator create: err=%v, want no-creator error (not a panic)", err)
	}
	if _, err := os.Stat(filepath.Join(root, "src", "nocreator.go")); !os.IsNotExist(err) {
		t.Fatalf("nil-creator create wrote a file: stat err=%v", err)
	}
	if got := tr.AgentFiles(); len(got) != 0 {
		t.Fatalf("agent files = %v, want none after failed creates", got)
	}

	out, err := tool.Execute(ctx, hierarchyJSONInput(t,
		SmartCreateInput{Path: filepath.Join(root, "src", "fresh.go")}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected hierarchy claim unconsumed by failed creates: %q", out)
	}
	if got := tr.AgentFiles(); len(got) != 1 || got[0] != "src/fresh.go" {
		t.Fatalf("agent files = %v, want [src/fresh.go]", got)
	}
}

// TestPatchToolHierarchyTriggerAndDedup mirrors the hierarchy_test.go
// policy for the other mutating tools: one multi-file Patch appends the
// scoped rule exactly once, the next Patch does not re-deliver, and the
// append never leaks into written bytes.
func TestPatchToolHierarchyTriggerAndDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	mainGo := filepath.Join(root, "src", "main.go")
	otherGo := filepath.Join(root, "src", "other.go")
	writeToolHierarchyFile(t, mainGo, "package main\n// old\n")
	writeToolHierarchyFile(t, otherGo, "package other\n// old\n")

	patchBoth := func(oldLine, newLine string) string {
		return "*** Begin Patch\n" +
			"*** Update File: " + mainGo + "\n" +
			"@@@ package main @@@\n" +
			"- " + oldLine + "\n" +
			"+ " + newLine + "\n" +
			"@@@ @@@\n" +
			"*** Update File: " + otherGo + "\n" +
			"@@@ package other @@@\n" +
			"- " + oldLine + "\n" +
			"+ " + newLine + "\n" +
			"@@@ @@@\n" +
			"*** End Patch"
	}

	out, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t, patchBoth("// old", "// new")))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Successfully applied patch to 2 file(s): ") {
		t.Fatalf("patch confirmation must stay verbatim first: %q", out)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected scoped rule appended on patch: %q", out)
	}
	if n := strings.Count(out, "GO-RULE-MARKER"); n != 1 {
		t.Fatalf("rule applicable to two patched files must append once per call, got %d: %q", n, out)
	}
	if data, _ := os.ReadFile(mainGo); string(data) != "package main\n// new\n" {
		t.Fatalf("hierarchy append must not leak into the patched file: %q", data)
	}

	out2, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t, patchBoth("// new", "// newer")))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}
}

// TestPatchToolHierarchyNoTriggerOnBinaryOrError proves binary Patch
// results and error Patches succeed/fail without consuming the claim.
func TestPatchToolHierarchyNoTriggerOnBinaryOrError(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	binTarget := filepath.Join(root, "src", "blob.go")
	textTarget := filepath.Join(root, "src", "main.go")
	writeToolHierarchyFile(t, textTarget, "package main\n// hello\n")

	// Errors (unparseable, then non-matching hunk) never trigger.
	if _, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t, "garbage")); err == nil {
		t.Fatal("unparseable patch: expected error")
	}
	if _, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t,
		guardedUpdatePatch(textTarget, "package main", "// absent", "// x", ""))); err == nil {
		t.Fatal("non-matching patch: expected error")
	}

	// Binary create succeeds without triggering.
	binPatch := "*** Begin Patch\n" +
		"*** Create File: " + binTarget + "\n" +
		"+ \x00\x01binary\n" +
		"*** End Patch"
	out, err := (PatchTool{}).Execute(ctx, guardedPatchInput(t, binPatch))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Successfully applied patch to 1 file(s): ") || strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("binary patch must succeed without triggering: %q", out)
	}
	if data, _ := os.ReadFile(binTarget); len(data) == 0 || data[0] != 0 {
		t.Fatalf("binary patch file = %q, want binary content written", data)
	}

	// Claim still unconsumed: a text patch delivers.
	out, err = (PatchTool{}).Execute(ctx, guardedPatchInput(t,
		guardedUpdatePatch(textTarget, "package main", "// hello", "// world", "")))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected claim unconsumed by error/binary patches: %q", out)
	}
}

// TestSmartCreateHierarchyTriggerAndDedup mirrors the Patch hierarchy
// policy for SmartCreate: append once on create, dedup afterwards.
func TestSmartCreateHierarchyTriggerAndDedup(t *testing.T) {
	root, ctx := setupHierarchyTriggerRoot(t)
	tool := &SmartCreateTool{Creator: NewSmartCreator(root)}

	target := filepath.Join(root, "src", "one.go")
	out, err := tool.Execute(ctx, hierarchyJSONInput(t, SmartCreateInput{Path: target}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Created file with boilerplate: ") || !strings.Contains(out, "GO-RULE-MARKER") {
		t.Fatalf("expected confirmation plus scoped rule on SmartCreate: %q", out)
	}
	if data, _ := os.ReadFile(target); strings.Contains(string(data), "GO-RULE-MARKER") {
		t.Fatalf("hierarchy append must not leak into the created file: %q", data)
	}

	out2, err := tool.Execute(ctx, hierarchyJSONInput(t, SmartCreateInput{Path: filepath.Join(root, "src", "two.go")}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out2, "GO-RULE-MARKER") {
		t.Fatalf("hierarchy file must be emitted once per session (claim dedup): %q", out2)
	}
}
