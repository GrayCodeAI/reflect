package analytics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

func setTestStorage(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	storage.SetTestDirs(t, dir)
}

func TestLogEvent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	storage.SetTestDirs(t, dir)
	stateDir := storage.StateDir()

	LogEvent("test_event", "session-123", map[string]interface{}{"key": "value"})

	// Verify file was created
	data, err := os.ReadFile(filepath.Join(stateDir, "analytics", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("expected events to be logged")
	}
	if !strings.Contains(string(data), "test_event") {
		t.Fatal("expected event name in log")
	}
}
