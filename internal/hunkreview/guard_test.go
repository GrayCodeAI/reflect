package hunkreview

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRollbackPreflightsEveryFileAndPreservesLaterEdits(t *testing.T) {
	ctx := context.Background()
	root := newRepo(t)
	tr := newTracker(t, root)
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "last"} {
		p := filepath.Join(root, name)
		tr.BeforeMutate(p)
		writeFile(t, p, "agent\n")
		tr.AfterMutate(p)
	}
	last := filepath.Join(root, "last")
	writeFile(t, last, "later manual work\n")
	tr.RecordToolResult(ctx, "Bash", map[string]any{"command": "echo hello"}, false)
	hunks, err := tr.Hunks(ctx)
	if err != nil || len(hunks) != 2 || !strings.Contains(hunks[1].Patch, "+agent") {
		t.Fatalf("lost the agent patch: %+v %v", hunks, err)
	}
	if err := tr.RejectHunk(ctx, hunks[1].ID); err == nil {
		t.Fatal("rejection would remove user content")
	}
	if err := tr.RestoreBaseline(ctx); err == nil {
		t.Fatal("should report conflict")
	}
	for name, want := range map[string]string{"first": "agent\n", "last": "later manual work\n"} {
		if have, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(have) != want {
			t.Errorf("%s = %q %v", name, have, err)
		}
	}
}

func TestRollbackChecksParentAndKeepsEditsSinceTurnStart(t *testing.T) {
	root := newRepo(t)
	f := filepath.Join(root, "inside", "a.txt")
	ctx := context.Background()
	writeFile(t, f, "at turn start")
	tr := newTracker(t, root)
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, f, "saved by editor")
	tr.BeforeMutate(f)
	writeFile(t, f, "agent")
	tr.AfterMutate(f)
	if err := tr.RestoreBaseline(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(f); string(got) != "saved by editor" {
		t.Fatalf("lost edit: %q", got)
	}
	tr.BeforeMutate(f)
	writeFile(t, f, "agent")
	tr.AfterMutate(f)
	elsewhere := t.TempDir()
	if err := os.Rename(filepath.Dir(f), filepath.Join(elsewhere, "real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "real"), filepath.Dir(f)); err != nil {
		t.Skip(err)
	}
	if err := tr.RestoreBaseline(ctx); err == nil {
		t.Fatal("rollback crossed a symlink")
	}
	if got, _ := os.ReadFile(f); string(got) != "agent" {
		t.Fatalf("overwrote external file: %q", got)
	}
}

func TestSelectiveRejectionKeepsOtherDecisions(t *testing.T) {
	ctx := t.Context()
	dir := newRepo(t)
	path := filepath.Join(dir, "two changes.txt")
	middle := strings.Repeat("context\n", 20)
	writeFile(t, path, "first\n"+middle+"last\n")
	tr := newTracker(t, dir)
	if err := tr.BeginTurn(ctx); err != nil {
		t.Fatal(err)
	}
	tr.BeforeMutate(path)
	writeFile(t, path, "new first\nextra\n"+middle+"new last\n")
	tr.AfterMutate(path)
	hunks, err := tr.Hunks(ctx)
	if err != nil || len(hunks) != 2 {
		t.Fatalf("expected two edits, got %v %v", hunks, err)
	}
	tr.AcceptHunk(hunks[1].ID)
	if err := tr.RejectHunk(ctx, hunks[0].ID); err != nil {
		t.Fatal(err)
	}
	remaining, err := tr.Hunks(ctx)
	if err != nil || len(remaining) != 1 || remaining[0].Decision != "accepted" {
		t.Fatalf("lost acceptance: %+v %v", remaining, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "first\n"+middle+"new last\n" {
		t.Fatalf("incorrect partial restore: %q", b)
	}
}
