package tool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupFile_NonExistent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	path := filepath.Join(tmp, "nofile.txt")
	bp, err := BackupFile(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if bp != "" {
		t.Fatalf("expected empty backup path, got %s", bp)
	}
}

func TestBackupFile_Success(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	path := filepath.Join(tmp, "test.txt")
	os.WriteFile(path, []byte("hello"), 0o644)

	bp, err := BackupFile(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if bp == "" {
		t.Fatal("expected non-empty backup path")
	}
	if _, err := os.Stat(bp); err != nil {
		t.Fatalf("backup file does not exist: %v", err)
	}
}

func TestRestoreFromBackup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	path := filepath.Join(tmp, "test.txt")
	os.WriteFile(path, []byte("original"), 0o644)

	_, err := BackupFile(path)
	if err != nil {
		t.Fatalf("backup failed: %v", err)
	}

	// Overwrite the file
	os.WriteFile(path, []byte("modified"), 0o644)

	if err := RestoreFromBackup(path); err != nil {
		t.Fatalf("restore failed: %v", err)
	}

	data, _ := os.ReadFile(path)
	if string(data) != "original" {
		t.Fatalf("expected 'original', got %q", string(data))
	}
}

// Between the agent's edit and /undo, somebody may have gone on with the file.
func TestUndoKeepsTheVersionItReplaces(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	path := filepath.Join(dir, "main.go")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const before, after = "before the agent", "by the agent, and then by hand"
	write(before)
	if _, err := BackupFile(path); err != nil {
		t.Fatal(err)
	}
	write(after)
	for i, want := range []string{before, after, before} {
		if _, err := UndoLatest(); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Fatalf("after undo %d: %q, want %q", i+1, got, want)
		}
	}

	// A file that is too large for a copy stays as it is.
	const large = 11 << 20
	write(strings.Repeat("x", large))
	if _, err := UndoLatest(); err == nil {
		t.Error("undo said that it restored a file it cannot keep a copy of")
	}
	if info, err := os.Stat(path); err != nil || info.Size() != large {
		t.Errorf("the file has %d bytes, %v, want %d", info.Size(), err, large)
	}
}

func TestListBackups(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	path := filepath.Join(tmp, "test.txt")
	os.WriteFile(path, []byte("v1"), 0o644)

	BackupFile(path)
	time.Sleep(1100 * time.Millisecond) // ensure distinct second-level timestamp
	os.WriteFile(path, []byte("v2"), 0o644)
	BackupFile(path)

	backups := ListBackups(path)
	if len(backups) < 2 {
		t.Fatalf("expected at least 2 backups, got %d", len(backups))
	}
}
