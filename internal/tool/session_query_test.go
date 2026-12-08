package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/sessionquery"
)

func TestSessionQueryTool_Execute(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", tmpDir)
	sessDir := filepath.Join(tmpDir, "sessions")
	_ = os.MkdirAll(sessDir, 0o755)

	dbPath := filepath.Join(tmpDir, "tool_session_query.db")
	svc, err := sessionquery.NewService(dbPath, sessDir)
	if err != nil {
		t.Fatalf("failed to create sessionquery service: %v", err)
	}
	defer func() { _ = svc.Close() }()

	sess := &session.Session{
		ID:       "tool-sess-1",
		Model:    "claude-3-7-sonnet",
		Provider: "anthropic",
		CWD:      tmpDir,
		Messages: []session.Message{
			{Role: "user", Content: "How to configure OpenTelemetry collector with Prometheus?"},
			{Role: "assistant", Content: "Configure otel-collector.yaml with prometheus exporter."},
		},
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := session.Save(sess); err != nil {
		t.Fatalf("failed to save session: %v", err)
	}

	qTool := SessionQueryTool{Service: svc}
	ctx := context.Background()

	// 1. Search for OpenTelemetry
	in, _ := json.Marshal(map[string]interface{}{
		"query":     "OpenTelemetry",
		"workspace": tmpDir,
	})
	out, err := qTool.Execute(ctx, in)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(out, "tool-sess-1") {
		t.Fatalf("output %q should contain session ID tool-sess-1", out)
	}
	if !strings.Contains(out, "OpenTelemetry") {
		t.Fatalf("output %q should contain OpenTelemetry", out)
	}

	// 2. Empty query returns error
	inEmpty, _ := json.Marshal(map[string]interface{}{
		"query": "",
	})
	_, err = qTool.Execute(ctx, inEmpty)
	if err == nil {
		t.Fatal("expected error for empty query, got nil")
	}

	// 3. No matches returns friendly response
	inNoMatch, _ := json.Marshal(map[string]interface{}{
		"query": "nonexistenttermxyz123",
	})
	outNoMatch, err := qTool.Execute(ctx, inNoMatch)
	if err != nil {
		t.Fatalf("Execute no match failed: %v", err)
	}
	if !strings.Contains(outNoMatch, "No matching messages found") {
		t.Fatalf("expected 'No matching messages found', got %s", outNoMatch)
	}
}

func TestSessionQueryCompressedHistory(t *testing.T) {
	state := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", state)
	dir := filepath.Join(state, "sessions")
	svc, err := sessionquery.NewService(filepath.Join(state, "index.db"), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	q := SessionQueryTool{Service: svc}
	sess := &session.Session{ID: "dual-format", CWD: state, Messages: []session.Message{{Role: "user", Content: "plaintext"}}}
	assertSearch := func(term string, match bool) {
		t.Helper()
		input, err := json.Marshal(SessionQueryInput{Query: term, Workspace: state})
		if err != nil {
			t.Fatal(err)
		}
		out, err := q.Execute(context.Background(), input)
		if err != nil || strings.Contains(out, sess.ID) != match {
			t.Fatalf("search %q expected match %t, got %q (%v)", term, match, out, err)
		}
	}
	if err := session.Save(sess); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, sess.ID+".jsonl")
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(plain, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	assertSearch("plaintext", true)

	sess.Messages[0].Content = "compressed"
	sess.Events = []eventlog.WireEvent{{Type: eventlog.UserMessage, Seq: 1, Data: json.RawMessage(`{"role":"user","content":"compressed"}`)}}
	if err := session.SaveWithZstd(sess); err != nil {
		t.Fatal(err)
	}
	compressed := plain + ".zstd"
	if err := os.Chtimes(compressed, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	assertSearch("compressed", true)
	assertSearch("plaintext", false)

	if err := os.Remove(plain); err != nil {
		t.Fatal(err)
	}
	assertSearch("compressed", true)
	sess.Messages[0].Content = "replacement"
	if err := session.Save(sess); err != nil {
		t.Fatal(err)
	}
	assertSearch("replacement", true)
	assertSearch("compressed", false)

	if err := os.Remove(compressed); err != nil {
		t.Fatal(err)
	}
	assertSearch("replacement", false)
}

func TestSessionQueryAlternatePersistence(t *testing.T) {
	for _, backend := range []string{"sqlite", "generations"} {
		t.Run(backend, func(t *testing.T) {
			state := t.TempDir()
			t.Setenv("REFLECT_STATE_DIR", state)
			t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
			file := &session.Session{ID: "from-jsonl", CWD: state, Messages: []session.Message{{Role: "user", Content: "quartz"}}}
			if err := session.Save(file); err != nil {
				t.Fatal(err)
			}
			t.Setenv("REFLECT_SESSION_BACKEND", backend)
			stored := &session.Session{ID: "from-sqlite", CWD: state, Messages: []session.Message{{Role: "user", Content: "quartz"}}}
			if err := session.Save(stored); err != nil {
				t.Fatal(err)
			}
			svc, err := sessionquery.NewService(filepath.Join(state, "query.db"), filepath.Join(state, "sessions"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Close() })
			input, err := json.Marshal(SessionQueryInput{Query: "quartz", Workspace: state})
			if err != nil {
				t.Fatal(err)
			}
			q := SessionQueryTool{Service: svc}
			out, err := q.Execute(context.Background(), input)
			if err != nil || !strings.Contains(out, file.ID) || !strings.Contains(out, stored.ID) {
				t.Fatalf("initial search returned %q, %v", out, err)
			}
			if err := session.Delete(file.ID); err != nil {
				t.Fatal(err)
			}
			stored.Messages[0].Content = "replaced"
			if err := session.Save(stored); err != nil {
				t.Fatal(err)
			}
			out, err = q.Execute(context.Background(), input)
			if err != nil || !strings.Contains(out, "No matching messages") {
				t.Fatalf("search after removal returned %q, %v", out, err)
			}
		})
	}
}
