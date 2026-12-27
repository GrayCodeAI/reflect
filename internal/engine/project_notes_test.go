package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectNotesFollowTheWorkspaceWithoutGrowingThePrompt(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	dir := t.TempDir()
	note := "Run the parser suite before shipping"
	if err := SetProjectNotes(dir, note); err != nil {
		t.Fatal(err)
	}
	if err := SetProjectNotes(dir, "ghp_"+strings.Repeat("x", 36)); err == nil {
		t.Fatal("accepted a token")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatal("notes leaked into project")
	}
	for range 2 {
		sess := NewSession("", "fixture", "base", nil)
		sess.SetWorkingDir(dir)
		opts := func() string { return sess.buildTurnOptions(turnContext{activeModel: "fixture"}).System }
		if strings.Contains(opts(), note) {
			t.Fatal("notes included without host opt-in")
		}
		sess.EnableProjectNotes()
		for range 2 {
			if strings.Count(opts(), note) != 1 || strings.Contains(sess.Persistence().System(), note) {
				t.Fatal("notes accumulated or missing")
			}
		}
		sess.SetWorkingDir(t.TempDir())
		if strings.Contains(opts(), note) {
			t.Fatal("notes leaked between projects")
		}
		sess.SetWorkingDir(dir)
		sess.SetFixedSystemPrompt("operator")
		if strings.Contains(opts(), note) {
			t.Fatal("operator prompt replaced")
		}
	}
	if err := ClearProjectNotes(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := ProjectNotes(dir); err != nil || got != "" {
		t.Fatalf("clearing notes: %q %v", got, err)
	}
}

func TestPreviewWriteRefusesExternalPaths(t *testing.T) {
	session := NewSession("", "fixture", "base", nil)
	dir, other := t.TempDir(), t.TempDir()
	session.SetWorkingDir(dir)
	outside := filepath.Join(other, "file")
	if err := os.WriteFile(outside, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := session.Tools().PreviewWrite(outside, "text"); ok {
		t.Fatal("read outside workspace")
	}
	if err := os.Symlink(other, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if _, ok := session.Tools().PreviewWrite("link/file", "text"); ok {
		t.Fatal("followed external symlink")
	}
}
