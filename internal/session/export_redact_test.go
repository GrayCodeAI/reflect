package session

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/types"
)

func TestRedactSecrets(t *testing.T) {
	t.Parallel()
	inputs := []string{
		"sk-ant-api01-abc123def456",
		"normal text",
		"",
		"OPENAI_KEY=sk-test123",
	}
	for _, input := range inputs {
		_ = RedactSecrets(input) // just verify no panic
	}
}

func TestRedactSessionMessages(t *testing.T) {
	sess := &Session{
		Messages: []Message{
			{Role: "user", Content: "my key is sk-ant-api01-secret123456"},
			{Role: "assistant", Content: "I see your key"},
			{Role: "user", Content: "no secrets here"},
		},
	}
	redacted := redactSessionMessages(sess)
	if redacted == nil {
		t.Fatal("redacted should not be nil")
	}
}

// TestRedactToolArguments_Nested guards against leaking secrets buried inside
// nested maps/slices of tool arguments (previously only top-level strings were
// redacted).
func TestRedactToolArguments_Nested(t *testing.T) {
	const secret = "sk-ant-api01-secret123456"
	args := map[string]interface{}{
		"top":    "key=" + secret,
		"env":    map[string]interface{}{"API_TOKEN": secret, "safe": "value"},
		"list":   []interface{}{secret, "plain", map[string]interface{}{"deep": secret}},
		"number": 42,
	}
	out := redactToolArguments(args)

	var found bool
	var walk func(v interface{})
	walk = func(v interface{}) {
		switch val := v.(type) {
		case string:
			if strings.Contains(val, secret) {
				found = true
			}
		case map[string]interface{}:
			for _, item := range val {
				walk(item)
			}
		case []interface{}:
			for _, item := range val {
				walk(item)
			}
		}
	}
	walk(out)
	if found {
		t.Fatalf("secret leaked in redacted tool arguments: %#v", out)
	}
	// Non-secret scalars are preserved.
	if out["number"] != 42 {
		t.Errorf("non-string scalar should be preserved, got %#v", out["number"])
	}
}

// A redacted export is what people share. The session repeats a secret from the
// chat in its title, in the summary of its branch and in its events.
func TestRedactedExportsHaveNoSecrets(t *testing.T) {
	const token, password, key = "sk-ant-api01-0123456789abcdef", "hunter2-hunter2", "b3BlbnNzaC1rZXktdjE"
	secrets := "token " + token + "\npassword=\"" + password + "\"\n" +
		"-----BEGIN OPENSSH PRIVATE KEY-----\n" + key + "\n-----END OPENSSH PRIVATE KEY-----\ndone"
	event, err := json.Marshal(map[string]any{"role": "user", "content": secrets, "nanos": int64(1766444523123456789)})
	if err != nil {
		t.Fatal(err)
	}
	sess := &Session{
		ID: "shared", Name: "Use " + token, BranchSummary: "Asked to use " + token,
		Messages: []Message{
			{Role: "user", Content: secrets, ContentParts: []types.ContentPart{{Type: "text", Text: secrets}}},
			{Role: "assistant", Thinking: secrets, ToolUse: []ToolCall{{ID: "a", Name: "Bash", Arguments: map[string]any{"command": secrets}}}},
			{Role: "user", ToolResults: []ToolResult{{ToolUseID: "a", Content: secrets}}},
		},
		Events: []eventlog.WireEvent{{Type: eventlog.UserMessage, Seq: 1, Data: event}},
	}

	exports := map[string]string{}
	for _, format := range []string{"json", "md"} {
		data, err := Export(sess, format, true)
		if err != nil {
			t.Fatal(err)
		}
		exports[format] = string(data)
	}
	archive, err := ExportSessionZIP(sess, ExportZIPOptions{RedactSecrets: true})
	if err != nil {
		t.Fatal(err)
	}
	files, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files.File {
		f, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		exports["zip: "+file.Name] = string(data)
	}
	for name, text := range exports {
		for _, secret := range []string{token, "hunter2", key} {
			if strings.Contains(text, secret) {
				t.Errorf("%s contains %s", name, secret)
			}
		}
	}
	if !strings.Contains(exports["json"], "1766444523123456789") || !strings.Contains(exports["json"], "done") {
		t.Errorf("redaction damaged the event: %s", exports["json"])
	}
	if sess.Messages[1].ToolUse[0].Arguments["command"] != secrets || !bytes.Equal(sess.Events[0].Data, event) {
		t.Error("exporting changed the session itself")
	}
}

func TestExport_JSON(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	_ = os.MkdirAll(setTestSessionsDir(t, dir), 0o755)

	sess := &Session{
		ID: "export-json", Model: "test", CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Messages: []Message{{Role: "user", Content: "hello"}, {Role: "assistant", Content: "hi"}},
	}
	_ = Save(sess)

	exported, err := Export(sess, "json", false)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(exported) == 0 {
		t.Error("should produce output")
	}
}

func TestExport_Markdown(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	_ = os.MkdirAll(setTestSessionsDir(t, dir), 0o755)

	sess := &Session{
		ID: "export-md", Model: "test", CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Messages: []Message{{Role: "user", Content: "explain"}, {Role: "assistant", Content: "sure"}},
	}
	_ = Save(sess)

	exported, err := Export(sess, "md", true)
	if err != nil {
		t.Fatalf("Export markdown: %v", err)
	}
	if len(exported) == 0 {
		t.Error("should produce output")
	}
}
