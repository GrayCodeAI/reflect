package session

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/eventlog/zstdz"
)

func TestSaveWithZstdRoundTrip(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	want := &Session{
		ID: "test-zstd", CWD: t.TempDir(), Model: "model", Provider: "provider",
		ParentSessionID: "parent", DelegationDepth: 2, Fence: "fence",
		Messages: []Message{{Role: "user", Content: "hello"}},
		Events: []eventlog.WireEvent{{
			Type: eventlog.UserMessage, Seq: 1, Data: json.RawMessage(`{"role":"user","content":"hello"}`),
		}},
	}
	if err := SaveWithZstd(want); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		got, err := Load(want.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.ParentSessionID != want.ParentSessionID || got.DelegationDepth != want.DelegationDepth || got.Fence != want.Fence ||
			got.CWD != want.CWD || got.Model != want.Model || got.Provider != want.Provider ||
			!reflect.DeepEqual(got.Messages, want.Messages) || !reflect.DeepEqual(got.Events, want.Events) {
			t.Fatalf("roundtrip got %+v, want %+v", got, want)
		}
	}
	check()
	// Ordinary autosaves update the compressed artifact.
	want.Messages[0].Content = "updated"
	if err := Save(want); err != nil {
		t.Fatal(err)
	}
	check()
	compressedPath := jsonlPathForCompressed(want.ID, true)
	plainPath := jsonlPathFor(want.ID)
	if _, err := os.Stat(plainPath); !os.IsNotExist(err) {
		t.Fatalf("expected no plain artifact, got %v", err)
	}
	// Releases that wrote frames under .jsonl must still recover their events.
	if err := os.Rename(compressedPath, plainPath); err != nil {
		t.Fatal(err)
	}
	if got := detectCompression(plainPath); got != JsonlCompressionZstd {
		t.Fatalf("expected a Zstandard event frame, got %s", got)
	}
	check()
}

func TestZstdCompressionDetect(t *testing.T) {
	dir := t.TempDir()

	header := `{"type":"session_meta","id":"zstd-test","model":"gpt-4","provider":"openai","cwd":"` + dir + `"}` + "\n"
	compressed, err := zstdz.CompressFrame([]byte(`{"type":"message.user","seq":1}`))
	if err != nil {
		t.Fatal(err)
	}

	// Write raw zstd frame bytes (not JSON-encoded) after the header
	content := header + string(compressed) + "\n"
	path := filepath.Join(dir, "zstd-test.jsonl.zstd")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	comp := detectCompression(path)
	if comp != JsonlCompressionZstd {
		t.Fatalf("expected zstd compression, got %s", comp)
	}

	// Write a plaintext file
	plainPath := filepath.Join(dir, "plain-test.jsonl")
	if err := os.WriteFile(plainPath, []byte(header+`{"role":"user","content":"hi"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	comp = detectCompression(plainPath)
	if comp != JsonlCompressionNone {
		t.Fatalf("expected none compression, got %s", comp)
	}
}

func TestParseHeaderMeta(t *testing.T) {
	dir := t.TempDir()
	header := `{"type":"session_meta","id":"header-test","model":"gpt-4","provider":"openai","name":"My Session","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","format_version":1}` + "\n"
	msgLine := `{"role":"user","content":"hello world"}` + "\n"
	content := header + msgLine + `{"type":"message.user","seq":1}` + "\n"

	path := filepath.Join(dir, "header-test.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	meta, err := parseHeaderMeta(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta["id"] != "header-test" {
		t.Errorf("expected id 'header-test', got %v", meta["id"])
	}
	if meta["name"] != "My Session" {
		t.Errorf("expected name 'My Session', got %v", meta["name"])
	}
	if meta["format_version"] != float64(1) {
		t.Errorf("expected format_version 1, got %v", meta["format_version"])
	}
}

func TestSessionLogScannerSeqValidation(t *testing.T) {
	header := `{"type":"session_meta","id":"seq-test","model":"gpt-4","provider":"openai","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","format_version":1}` + "\n"
	// Seq 1 then seq 3 (gap — should trigger issue)
	content := header + `{"type":"message.user","seq":1,"at":"2026-01-01T00:00:00Z"}` + "\n" +
		`{"type":"message.user","seq":3,"at":"2026-01-01T00:00:00Z"}` + "\n"

	scanner := NewSessionLogScanner(bytes.NewReader([]byte(content)), "seq-test")
	_ = scanner.Scan()
	if scanner.Error() == nil {
		t.Fatal("expected seq gap error, got nil")
	}
	t.Logf("seq scanner error: %v", scanner.Error())
}

func TestSessionLogScannerCommittedBytes(t *testing.T) {
	header := `{"type":"session_meta","id":"committed-test","model":"gpt-4","provider":"openai","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}` + "\n"
	msg := `{"role":"user","content":"hi"}` + "\n"
	content := header + msg

	scanner := NewSessionLogScanner(bytes.NewReader([]byte(content)), "committed-test")
	if err := scanner.Scan(); err != nil {
		t.Fatal(err)
	}
	if scanner.Header() == nil {
		t.Fatal("expected header")
	}
	if scanner.Header()["id"] != "committed-test" {
		t.Errorf("expected id 'committed-test'")
	}
	if len(scanner.Messages()) != 1 {
		t.Fatalf("expected 1 message, got %d", len(scanner.Messages()))
	}
}

func TestListWithZstdExtensions(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	want := &Session{ID: "both", CWD: t.TempDir(), Model: "old"}
	if err := Save(want); err != nil {
		t.Fatal(err)
	}
	want.Model = "current"
	if err := SaveWithZstd(want); err != nil {
		t.Fatal(err)
	}
	fresh := &Session{ID: "fresh", CWD: want.CWD}
	if err := Save(fresh); err != nil {
		t.Fatal(err)
	}
	for i, path := range []string{jsonlPathForCompressed(want.ID, true), jsonlPathFor(fresh.ID), jsonlPathFor(want.ID)} {
		stamp := time.Unix(1700000000+int64(i), 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := List()
	if err != nil || len(entries) != 2 || entries[0].ID != fresh.ID || entries[1].Model != want.Model {
		t.Fatalf("List returned %+v, %v", entries, err)
	}
	latest, err := LoadLatestForCWD(want.CWD)
	if err != nil || latest.ID != fresh.ID {
		t.Fatalf("LoadLatestForCWD returned %+v, %v", latest, err)
	}
}

func TestLoadCompleteZstdFramesBeforeTornAppend(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	want := &Session{ID: "batches", Events: []eventlog.WireEvent{
		{Type: eventlog.UserMessage, Seq: 1, Data: json.RawMessage(`{"role":"user","content":"one"}`)},
	}}
	if err := SaveWithZstd(want); err != nil {
		t.Fatal(err)
	}
	next, err := zstdz.CompressFrame([]byte(`{"type":"message.assistant","seq":2,"data":{"role":"assistant","content":"two"}}` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	path := jsonlPathForCompressed(want.ID, true)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Two valid batches and half a final frame.
	raw = append(raw, next...)
	raw = append(raw, next[:len(next)/2]...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(want.ID)
	if err != nil || len(got.Events) != 2 || got.Events[1].Type != eventlog.AssistantMsg {
		t.Fatalf("Load returned %+v, %v", got, err)
	}
}

func TestListRetainsTitlesAndFirstUserMessageAcrossBackends(t *testing.T) {
	for _, backend := range []string{"jsonl", "zstd", "sqlite", "generations", "legacy"} {
		t.Run(backend, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			mode := backend
			if backend == "zstd" || backend == "legacy" {
				mode = "jsonl"
			}
			t.Setenv("REFLECT_SESSION_BACKEND", mode)
			s := &Session{ID: "named", ParentSessionID: "root", Name: "Session title", Model: "model", CWD: "/project", Messages: []Message{{Role: "user", Content: "earlier prompt"}}}
			var err error
			switch backend {
			case "zstd":
				err = SaveWithZstd(s)
			case "legacy":
				data, marshalErr := json.MarshalIndent(s, "", "  ")
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				if err = os.MkdirAll(sessionsDir(), 0o700); err == nil {
					err = os.WriteFile(legacyPathFor(s.ID), data, 0o600)
				}
			default:
				err = Save(s)
			}
			if err != nil {
				t.Fatal(err)
			}
			entries, err := List()
			if err != nil || len(entries) != 1 || entries[0].Label() != s.Name || entries[0].Preview != "earlier prompt" || entries[0].CWD != s.CWD || entries[0].ParentSessionID != s.ParentSessionID {
				t.Fatalf("saved inventory: %+v, %v", entries, err)
			}
		})
	}
}
