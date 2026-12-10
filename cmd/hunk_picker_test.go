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

// TestHunkPickerRejectAllRestoresBaseline covers the R key end to end:
// first R arms an inline confirm (files untouched), Esc cancels it, then
// R + Enter executes RestoreBaseline — the agent edit is reverted, the
// agent-created file is deleted, and the user's pre-turn edit survives
// because it is part of the captured baseline.
func TestHunkPickerRejectAllRestoresBaseline(t *testing.T) {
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
	// User edit (line A) before the turn.
	if err := os.WriteFile(f, []byte("A USER\nB orig\nC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := hunkreview.NewTrackerWithShadow(root, "picker-rejectall-test", filepath.Join(t.TempDir(), "shadow"))
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	// Agent edits line B and creates a new file during the turn.
	tr.BeforeMutate(f)
	if err := os.WriteFile(f, []byte("A USER\nB AGENT\nC\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr.AfterMutate(f)
	created := filepath.Join(root, "created.txt")
	tr.BeforeMutate(created)
	if err := os.WriteFile(created, []byte("agent created\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr.AfterMutate(created)

	p := NewHunkPicker(tr)
	if err := p.Open(); err != nil {
		t.Fatal(err)
	}
	if len(p.hunks) < 2 {
		t.Fatalf("picker hunks = %d, want agent edit + created file (>=2): %+v", len(p.hunks), p.hunks)
	}
	if !strings.Contains(p.View(), "R reject all") {
		t.Fatalf("help line must advertise R reject-all:\n%s", p.View())
	}

	// First R only arms the confirm; nothing on disk changes yet.
	if !p.Update(pickerKey('R')) {
		t.Fatal("R key must be handled")
	}
	if !p.confirmingRejectAll {
		t.Fatal("first R must arm the reject-all confirm")
	}
	if !strings.Contains(p.status, "reject all") {
		t.Fatalf("confirm status = %q, want reject-all prompt", p.status)
	}
	data, _ := os.ReadFile(f)
	if string(data) != "A USER\nB AGENT\nC\n" {
		t.Fatalf("arming confirm must not touch files yet, got %q", data)
	}

	// Esc cancels the confirm and keeps the picker open.
	if !p.Update(tea.KeyPressMsg{Code: tea.KeyEsc}) {
		t.Fatal("Esc during confirm must be handled")
	}
	if p.confirmingRejectAll || !p.IsOpen() {
		t.Fatal("Esc must cancel the confirm and keep the picker open")
	}
	if !strings.Contains(p.status, "cancelled") {
		t.Fatalf("cancel status = %q, want cancellation notice", p.status)
	}
	data, _ = os.ReadFile(f)
	if string(data) != "A USER\nB AGENT\nC\n" {
		t.Fatalf("cancelled reject-all must leave agent edits in place, got %q", data)
	}

	// R then Enter confirms: baseline restored, created file gone, user
	// pre-edit intact, and the refreshed patch set is empty.
	if !p.Update(pickerKey('R')) || !p.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) {
		t.Fatal("R + Enter confirm must be handled")
	}
	if p.confirmingRejectAll {
		t.Fatal("confirm must disarm after executing")
	}
	data, _ = os.ReadFile(f)
	if string(data) != "A USER\nB orig\nC\n" {
		t.Fatalf("after reject-all: %q, want user edit intact + agent line restored to baseline", data)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("agent-created file must be removed by reject-all, stat err=%v", err)
	}
	if len(p.hunks) != 0 {
		t.Fatalf("picker must refresh to 0 hunks after reject-all, got %d (%+v)", len(p.hunks), p.hunks)
	}
	if !strings.Contains(p.status, "baseline restored") {
		t.Fatalf("status = %q, want baseline-restored confirmation", p.status)
	}
}

// TestHunkPickerRejectAllReportsSkippedBaseline: a file whose baseline was
// skipped at capture (size cap) is reported verbatim in the status line,
// never guessed at, while the restorable file is still restored. The
// second R press (instead of Enter) confirms here.
func TestHunkPickerRejectAllReportsSkippedBaseline(t *testing.T) {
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
	small := filepath.Join(root, "small.txt")
	big := filepath.Join(root, "big.txt")
	if err := os.WriteFile(small, []byte("small orig\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 5000)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "init")

	tr := hunkreview.NewTrackerWithShadow(root, "picker-rejectall-skip-test", filepath.Join(t.TempDir(), "shadow"))
	tr.SetCaps(1024, 4096) // big.txt exceeds the per-file cap: baseline skipped
	ctx := context.Background()
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(small)
	if err := os.WriteFile(small, []byte("small AGENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr.AfterMutate(small)
	tr.BeforeMutate(big)
	if err := os.WriteFile(big, []byte("big AGENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr.AfterMutate(big)

	p := NewHunkPicker(tr)
	if err := p.Open(); err != nil {
		t.Fatal(err)
	}
	if len(p.hunks) == 0 {
		t.Fatal("picker must list agent hunks before reject-all")
	}
	p.Update(pickerKey('R'))
	p.Update(pickerKey('R')) // second R confirms

	data, _ := os.ReadFile(small)
	if string(data) != "small orig\n" {
		t.Fatalf("restorable file after reject-all = %q, want baseline restored", data)
	}
	data, _ = os.ReadFile(big)
	if string(data) != "big AGENT\n" {
		t.Fatalf("skipped-baseline file must be left untouched (reported, not guessed), got %q", data)
	}
	if !strings.Contains(p.status, "big.txt") || !strings.Contains(p.status, "no baseline") {
		t.Fatalf("status = %q, want verbatim skipped-baseline report for big.txt", p.status)
	}
	if !p.IsOpen() {
		t.Fatal("picker must stay open after a partial reject-all so the user can see the report")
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
