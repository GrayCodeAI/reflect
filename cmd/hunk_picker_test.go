package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/GrayCodeAI/reflect/internal/hunkreview"
)

func pickerKey(code rune) tea.KeyMsg {
	return tea.KeyPressMsg{Code: code, Text: string(code)}
}

func TestHunkPickerRejectKeyPreservesUserEdit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		c := exec.CommandContext(context.Background(), "git", args...)
		c.Dir = root
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
	}
	run("init")
	run("config", "user.email", "t@t.com")
	run("config", "user.name", "T")
	f := filepath.Join(root, "code.txt")
	if err := os.WriteFile(f, []byte("A orig\nB orig\nC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "init")
	// User edit (line A) before the turn; agent edit (line B) during it.
	if err := os.WriteFile(f, []byte("A USER\nB orig\nC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := hunkreview.NewTrackerWithShadow(root, "picker-test", filepath.Join(t.TempDir(), "shadow"))
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(f)
	if err := os.WriteFile(f, []byte("A USER\nB AGENT\nC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr.AfterMutate(f)

	p := NewHunkPicker(tr)
	if err := p.Open(); err != nil {
		t.Fatal(err)
	}
	if len(p.hunks) != 1 {
		t.Fatalf("picker hunks = %d, want 1", len(p.hunks))
	}
	if !p.Update(pickerKey('r')) {
		t.Fatal("r key must be handled")
	}
	data, _ := os.ReadFile(f)
	if string(data) != "A USER\nB orig\nC\n" {
		t.Fatalf("after picker reject: %q, want user edit intact + agent line restored", data)
	}
	if len(p.hunks) != 0 {
		t.Fatalf("picker should refresh to 0 hunks after reject, got %d", len(p.hunks))
	}
	if !strings.Contains(p.View(), "No agent hunks") {
		t.Fatalf("empty view must say so:\n%s", p.View())
	}
	// Esc closes.
	if !p.Update(tea.KeyPressMsg{Code: tea.KeyEsc}) || p.IsOpen() {
		t.Fatal("Esc must close the picker")
	}
}

func TestHunkPickerAcceptKey(t *testing.T) {
	tr := hunkreview.NewTrackerWithShadow(t.TempDir(), "s", filepath.Join(t.TempDir(), "shadow"))
	p := &HunkPicker{
		open:    true,
		tracker: tr,
		hunks:   []hunkreview.Hunk{{ID: "abc", File: "x.go", Header: "@@ -1 +1 @@", Added: 1}},
	}
	if !p.Update(pickerKey('a')) {
		t.Fatal("a key must be handled")
	}
	if tr.Decisions()["abc"] != "accepted" {
		t.Fatalf("decisions = %v", tr.Decisions())
	}
}
