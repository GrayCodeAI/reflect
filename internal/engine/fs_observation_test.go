package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/engine/safety"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func runObservationPipeline(p *tool.Pipeline, name string, args map[string]any, execFn func() (string, bool)) (string, bool) {
	req := tool.ToolRequest{Call: types.ToolCall{Name: name, Arguments: args}}
	if err := p.Run(tool.StagePreExecute, context.Background(), req, nil); err != nil {
		return err.Error(), true
	}
	out, isErr := execFn()
	res := &tool.ToolResult{Request: req, Output: out, IsError: isErr}
	_ = p.Run(tool.StagePostExecute, context.Background(), req, res)
	return res.Output, res.IsError
}

func TestFSObservationTracker_ReadEditStalenessLifecycle(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "code.go")
	if err := os.WriteFile(file, []byte("package p\nvar x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tracker := NewFSObservationTracker(true)
	p := tool.NewPipeline()
	p.Register(tool.StagePreExecute, tracker.PreInterceptor())
	p.Register(tool.StagePostExecute, tracker.PostInterceptor())

	// Unread Edit rejected under strict mode.
	out, isErr := runObservationPipeline(p, "Edit", map[string]any{"path": file}, func() (string, bool) {
		return "ok", false
	})
	if !isErr || !strings.Contains(out, "FS_NOT_OBSERVED") {
		t.Fatalf("expected FS_NOT_OBSERVED before Read, got isErr=%v out=%q", isErr, out)
	}

	// StrReplaceEditor str_replace always rejects before view.
	out, isErr = runObservationPipeline(p, "StrReplaceEditor", map[string]any{"command": "str_replace", "path": file}, func() (string, bool) {
		return "ok", false
	})
	if !isErr || !strings.Contains(out, "FS_NOT_OBSERVED") {
		t.Fatalf("expected FS_NOT_OBSERVED for StrReplaceEditor, got %q", out)
	}

	// Read records observation.
	_, isErr = runObservationPipeline(p, "Read", map[string]any{"path": file}, func() (string, bool) {
		return "package p\n", false
	})
	if isErr {
		t.Fatal("Read failed unexpectedly")
	}

	// Sequential Edit succeeds and advances observed state after mutating file.
	out, isErr = runObservationPipeline(p, "Edit", map[string]any{"path": file}, func() (string, bool) {
		if err := os.WriteFile(file, []byte("package p\nvar x = 2\n"), 0o644); err != nil {
			return err.Error(), true
		}
		return "edited", false
	})
	if isErr || out != "edited" {
		t.Fatalf("first Edit failed: isErr=%v out=%q", isErr, out)
	}

	// Simulate external modification after session Edit.
	future := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(file, []byte("package p\nvar x = 999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, future, future); err != nil {
		t.Fatal(err)
	}

	// Next Edit rejects with STALE_FILE until Read re-observes disk.
	out, isErr = runObservationPipeline(p, "Edit", map[string]any{"path": file}, func() (string, bool) {
		return "should not run", false
	})
	if !isErr || !strings.Contains(out, "STALE_FILE") {
		t.Fatalf("expected STALE_FILE after external modification, got isErr=%v out=%q", isErr, out)
	}

	// Re-Read refreshes observation, allowing Edit again.
	_, _ = runObservationPipeline(p, "Read", map[string]any{"path": file}, func() (string, bool) {
		return "package p\nvar x = 999\n", false
	})
	out, isErr = runObservationPipeline(p, "Edit", map[string]any{"path": file}, func() (string, bool) {
		return "edited again", false
	})
	if isErr || out != "edited again" {
		t.Fatalf("expected Edit after re-Read to succeed, got isErr=%v out=%q", isErr, out)
	}
}

func TestFSObservationTracker_AbsentToCreateStaleness(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "new_file.go")

	tracker := NewFSObservationTracker(true)
	p := tool.NewPipeline()
	p.Register(tool.StagePreExecute, tracker.PreInterceptor())
	p.Register(tool.StagePostExecute, tracker.PostInterceptor())

	// Failed Read with FS_NOT_FOUND records confirmed absence.
	_, _ = runObservationPipeline(p, "Read", map[string]any{"path": missing}, func() (string, bool) {
		return "file not found: " + missing, true
	})

	// Editing a confirmed-absent file returns FS_NOT_FOUND.
	out, isErr := runObservationPipeline(p, "Edit", map[string]any{"path": missing}, func() (string, bool) {
		return "bad", false
	})
	if !isErr || !strings.Contains(out, "FS_NOT_FOUND") {
		t.Fatalf("expected FS_NOT_FOUND on Edit of absent file, got %q", out)
	}

	// External creation invalidates absent observation -> Write must fail with STALE_FILE.
	if err := os.WriteFile(missing, []byte("created externally"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, isErr = runObservationPipeline(p, "Write", map[string]any{"path": missing}, func() (string, bool) {
		return "overwrite", false
	})
	if !isErr || !strings.Contains(out, "STALE_FILE") {
		t.Fatalf("expected STALE_FILE when absent file appeared externally, got %q", out)
	}
}

func TestSession_FSObservationAndRepeatGuard(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "main.go")
	if err := os.WriteFile(target, []byte("package main\nvar v = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := tool.NewRegistry(tool.FileReadTool{}, tool.StrReplaceEditorTool{})
	sess := NewSession("test", "test", "system", reg)
	sess.Tools().SetWorkingDir(dir)
	sess.PermSvc().SetAllowedDirs([]string{dir})
	sess.PermSvc().SetAutonomy(safety.AutonomyYOLO)

	runTool := func(name string, args map[string]any) (string, bool) {
		ch := make(chan StreamEvent, 16)
		tc := types.ToolCall{ID: "tc-" + name, Name: name, Arguments: args}
		res := sess.Tools().ExecuteOne(context.Background(), tc, nil, ch, 0, "test")
		res = sess.Tools().PostProcess(context.Background(), res, 0, "test", 128000)
		return res.output, res.isErr
	}

	// StrReplaceEditor rejects str_replace before view.
	out, isErr := runTool("str_replace_editor", map[string]any{
		"command": "str_replace",
		"path":    target,
		"old_str": "var v = 1",
		"new_str": "var v = 2",
	})
	if !isErr || !strings.Contains(out, "FS_NOT_OBSERVED") {
		t.Fatalf("expected FS_NOT_OBSERVED via Session, got isErr=%v out=%q", isErr, out)
	}

	// View observes file, str_replace edits cleanly, external edit trips STALE_FILE.
	if out, isErr := runTool("str_replace_editor", map[string]any{"command": "view", "path": target}); isErr {
		t.Fatalf("view failed: %s", out)
	}
	if out, isErr := runTool("str_replace_editor", map[string]any{
		"command": "str_replace",
		"path":    target,
		"old_str": "var v = 1",
		"new_str": "var v = 2",
	}); isErr || !strings.Contains(out, "var v = 2") {
		t.Fatalf("str_replace failed after view: isErr=%v out=%q", isErr, out)
	}

	future := time.Now().Add(2 * time.Second)
	_ = os.WriteFile(target, []byte("package main\nvar v = 3\n"), 0o644)
	_ = os.Chtimes(target, future, future)
	out, isErr = runTool("str_replace_editor", map[string]any{
		"command": "str_replace",
		"path":    target,
		"old_str": "var v = 2",
		"new_str": "var v = 4",
	})
	if !isErr || !strings.Contains(out, "STALE_FILE") {
		t.Fatalf("expected STALE_FILE via Session, got isErr=%v out=%q", isErr, out)
	}

	// RepeatToolGuard triggers at 3 and 5, resets on AddUser.
	for i := 1; i <= 5; i++ {
		out, isErr = runTool("Read", map[string]any{"path": target})
		if isErr {
			t.Fatalf("Read #%d failed: %s", i, out)
		}
		if i == 3 && !strings.Contains(out, gentleRepeatReminder) {
			t.Fatalf("Read #3 missing gentle reminder: %q", out)
		}
		if i == 5 && !strings.Contains(out, "consecutive_calls: 5") {
			t.Fatalf("Read #5 missing detailed reminder: %q", out)
		}
	}
	sess.AddUser("try another angle")
	out, _ = runTool("Read", map[string]any{"path": target})
	if strings.Contains(out, "Repeated tool call detected") || strings.Contains(out, gentleRepeatReminder) {
		t.Fatalf("expected AddUser to reset RepeatToolGuard chain, got %q", out)
	}
}
