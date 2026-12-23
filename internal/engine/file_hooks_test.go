package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

// The documented Markdown hooks were never loaded. Those of a project hold for
// the sessions in it and need its trust; the user's own hold everywhere.
func TestMarkdownHooksRunInTheirProject(t *testing.T) {
	config := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", config)
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	project, other, clone := t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{project, clone} {
		write(filepath.Join(dir, ".reflect", "hooks", "note.md"), "---\nevent: PostToolUse\npattern: \"*.go\"\ncommand: ./note.sh ${tool} ${path}\n---\n")
		write(filepath.Join(dir, "note.sh"), "#!/bin/sh\necho noise\necho \"$#:$1:$2\" >> notes\n")
	}
	write(filepath.Join(config, "hooks", "mine.md"), "---\nevent: session_start\ncommand: touch mine\n---\n")
	store, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{project, other} {
		if err := store.Trust(dir, "test"); err != nil {
			t.Fatal(err)
		}
	}

	// Also the output of a hook must not get into ours.
	stdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = stdout }()

	for _, tc := range []struct {
		dir   string
		hooks int
		notes string
	}{
		{project, 2, "2:Write:" + filepath.Join(project, "a b.go")},
		{other, 1, ""},
		{clone, 1, ""},
	} {
		s := NewSession("", "", "test", tool.NewRegistry(tool.FileReadTool{}))
		s.SetWorkingDir(tc.dir)
		sub := s.SubSession("", "test", tool.NewRegistry())
		if got, sub := s.HookNames(), sub.HookNames(); len(got) != tc.hooks || len(sub) != tc.hooks {
			t.Errorf("hooks in %s: %v and %v for its sub-agent, want %d", tc.dir, got, sub, tc.hooks)
		}
		ctx := hooks.WithAdditionalHooks(context.Background(), s.HookBridge().FileHooks())
		for _, path := range []string{filepath.Join(tc.dir, "a b.go"), filepath.Join(tc.dir, "a.txt"), ""} {
			if err := hooks.Execute(ctx, hooks.EventPostTool, map[string]any{"tool": "Write", "path": path}); err != nil {
				t.Error(err)
			}
		}
		notes, _ := os.ReadFile(filepath.Join(tc.dir, "notes"))
		if got := strings.TrimSpace(string(notes)); got != tc.notes {
			t.Errorf("the hook in %s noted %q, want %q", tc.dir, got, tc.notes)
		}
	}
	_ = w.Close()
	buf := make([]byte, 100)
	if n, _ := r.Read(buf); n > 0 {
		t.Errorf("the hook printed %q to our output", buf[:n])
	}
}
