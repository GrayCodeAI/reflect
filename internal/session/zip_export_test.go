package session

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"io"
	"strings"
	"testing"
)

func TestExportSessionZIP_ContainsSubagentsMediaAndRedactsSecrets(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())

	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}
	imgURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	parent := &Session{
		ID:       "parent-zip-1",
		Model:    "claude-sonnet-4",
		Provider: "anthropic",
		Messages: []Message{
			{Role: "user", Content: "Use key sk-1234567890abcdef1234567890abcdef", Images: []string{imgURL}},
			{Role: "assistant", Content: "Done."},
		},
	}
	child := &Session{
		ID:              "child-zip-1",
		ParentSessionID: parent.ID,
		Model:           "claude-sonnet-4",
		Provider:        "anthropic",
		Messages: []Message{
			{Role: "user", Content: "Child task", Images: []string{imgURL}}, // shared media deduplicated
		},
	}
	if err := Save(parent); err != nil {
		t.Fatal(err)
	}
	if err := Save(child); err != nil {
		t.Fatal(err)
	}

	rawZip, err := ExportSessionZIP(parent, ExportZIPOptions{
		RedactSecrets:    true,
		IncludeSubagents: true,
	})
	if err != nil {
		t.Fatalf("ExportSessionZIP failed: %v", err)
	}

	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		t.Fatal(err)
	}

	names := map[string]string{}
	mediaCount := 0
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		names[f.Name] = string(b)
		if strings.HasPrefix(f.Name, "media/") {
			mediaCount++
		}
	}

	for _, req := range []string{"session.jsonl", "session.md", "subagents/child-zip-1/session.jsonl", "subagents/child-zip-1/session.md"} {
		if _, ok := names[req]; !ok {
			t.Fatalf("missing expected archive entry %q; got %v", req, names)
		}
	}
	if mediaCount != 1 {
		t.Fatalf("expected deduplicated media count = 1, got %d", mediaCount)
	}
	if strings.Contains(names["session.jsonl"], "sk-1234567890abcdef") {
		t.Fatal("secret leaked into exported session.jsonl")
	}
}
