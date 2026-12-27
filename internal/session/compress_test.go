package session

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCompressOldSessions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	// Create a session
	sess := &Session{
		ID:       "compress-test",
		Model:    "gpt-4o",
		Provider: "openai",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}
	if err := Save(sess); err != nil {
		t.Fatal(err)
	}

	// Set the file modification time to 10 days ago
	dir := sessionsDir()
	path := filepath.Join(dir, "compress-test.jsonl")
	oldTime := time.Now().Add(-10 * 24 * time.Hour)
	os.Chtimes(path, oldTime, oldTime)

	// Compress sessions older than 7 days
	count, err := CompressOldSessions(7 * 24 * time.Hour)
	if err != nil {
		t.Fatalf("CompressOldSessions error: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 compressed, got %d", count)
	}

	// Original should be gone
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("original file should be removed after compression")
	}

	// The session is still there for the user
	got, err := Load("compress-test")
	if err != nil {
		t.Fatalf("compressed session should load: %v", err)
	}
	if len(got.Messages) != 1 || got.Messages[0].Content != "hello" {
		t.Fatalf("compressed session changed: %+v", got.Messages)
	}
	list, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Preview != "hello" || !list[0].UpdatedAt.Equal(oldTime) {
		t.Fatalf("session list = %+v, want the session from %v", list, oldTime)
	}
}

// gc and /compress of earlier versions left .gz files, which no reader knows.
func TestCompressOldSessionsRestoresGzipped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	lastUse := time.Now().Add(-60 * 24 * time.Hour).Truncate(time.Second)
	files := map[string]string{
		"lines":  `{"id":"lines","updated_at":"` + lastUse.Format(time.RFC3339) + `"}` + "\n" + `{"role":"user","content":"hello"}` + "\n",
		"legacy": `{"id":"legacy","updated_at":"` + lastUse.Format(time.RFC3339) + `","messages":[{"role":"user","content":"hello"}]}`,
	}
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for id, content := range files {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write([]byte(content))
		_ = gz.Close()
		ext := map[string]string{"lines": ".jsonl.gz", "legacy": ".json.gz"}[id]
		if err := os.WriteFile(filepath.Join(sessionsDir(), id+ext), buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := CompressOldSessions(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	list, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !list[0].UpdatedAt.Equal(lastUse) || !list[1].UpdatedAt.Equal(lastUse) {
		t.Fatalf("session list = %+v, want both sessions from %v", list, lastUse)
	}
	for id := range files {
		if got, err := Load(id); err != nil || len(got.Messages) != 1 {
			t.Errorf("%s: %+v, %v", id, got, err)
		}
	}
}

// Old files may already hold a frame under the plain name, or many lines
// before the first prompt.
func TestCompressOldSessionsKeepsEveryLine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	long := &Session{ID: "long"}
	for i := range 30 {
		long.Messages = append(long.Messages, Message{Role: "assistant", Content: fmt.Sprintf("line %d", i)})
	}
	mixed := &Session{ID: "mixed", Messages: long.Messages}
	if err := Save(long); err != nil {
		t.Fatal(err)
	}
	if err := SaveWithZstd(mixed); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(sessionsDir(), "mixed.jsonl.zstd"), filepath.Join(sessionsDir(), "mixed.jsonl")); err != nil {
		t.Fatal(err)
	}
	if n, err := CompressOldSessions(-time.Hour); err != nil || n != 2 {
		t.Fatalf("compressed %d, %v", n, err)
	}
	for _, id := range []string{"long", "mixed"} {
		if got, err := DecompressSession(id); err != nil || len(got.Messages) != 30 || got.Messages[29].Content != "line 29" {
			t.Errorf("%s: %+v, %v", id, got, err)
		}
	}
}

func TestCompressOldSessions_RecentNotCompressed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	sess := &Session{
		ID:       "recent-test",
		Model:    "gpt-4o",
		Provider: "openai",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}
	if err := Save(sess); err != nil {
		t.Fatal(err)
	}

	count, err := CompressOldSessions(7 * 24 * time.Hour)
	if err != nil {
		t.Fatalf("CompressOldSessions error: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 compressed (recent file), got %d", count)
	}
}

func TestDecompressSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	sess := &Session{
		ID:       "decompress-test",
		Model:    "gpt-4o",
		Provider: "openai",
		Messages: []Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "hi there"},
		},
	}
	if err := Save(sess); err != nil {
		t.Fatal(err)
	}

	// Manually compress
	dir := sessionsDir()
	path := filepath.Join(dir, "decompress-test.jsonl")
	oldTime := time.Now().Add(-10 * 24 * time.Hour)
	os.Chtimes(path, oldTime, oldTime)
	CompressOldSessions(1 * 24 * time.Hour)

	// Decompress
	loaded, err := DecompressSession("decompress-test")
	if err != nil {
		t.Fatalf("DecompressSession error: %v", err)
	}
	if loaded.Model != "gpt-4o" {
		t.Fatalf("expected model gpt-4o, got %s", loaded.Model)
	}
	if len(loaded.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(loaded.Messages))
	}
	if loaded.Messages[0].Content != "hello" {
		t.Fatalf("expected first message 'hello', got %q", loaded.Messages[0].Content)
	}
}

func TestDecompressSession_NotFound(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	_, err := DecompressSession("nonexistent")
	if err == nil {
		t.Fatal("expected error for nonexistent session")
	}
}
