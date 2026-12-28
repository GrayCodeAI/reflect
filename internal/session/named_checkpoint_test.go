package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNamedCheckpointLabelsAreIndependent(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	names := []string{"api/v2", "api_v2", "api v2", "API_V2", "工作", "編輯", "__", strings.Repeat("a", 512)}
	for _, name := range names {
		if _, err := SaveNamedCheckpoint(name, &Session{ID: name}); err != nil {
			t.Errorf("save %q: %v", name, err)
		}
	}
	list, err := ListNamedCheckpoints()
	if err != nil || len(list) != len(names) {
		t.Fatalf("saved %d distinct labels, listed %d: %v", len(names), len(list), err)
	}
	for _, name := range names {
		got, err := LoadNamedCheckpoint("  " + name + " ")
		if err != nil || got.Name != name || got.Session.ID != name {
			t.Fatalf("load %q: %#v, %v", name, got, err)
		}
		if err := DeleteNamedCheckpoint(name); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadNamedCheckpoint(name); err == nil {
			t.Fatalf("deleted label %q still loads", name)
		}
	}
}

func TestNamedCheckpointLegacyLabelMustMatch(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	if err := os.MkdirAll(namedCheckpointsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(namedCheckpointsDir(), "api_v2.json")
	data, err := json.Marshal(&NamedCheckpoint{Name: "api/v2", Session: &Session{ID: "legacy"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNamedCheckpoint("api_v2"); err == nil {
		t.Error("loaded an unrelated legacy checkpoint")
	}
	if err := DeleteNamedCheckpoint("api_v2"); err == nil {
		t.Error("deleted an unrelated legacy checkpoint")
	}
	if _, err := SaveNamedCheckpoint("api_v2", &Session{ID: "other"}); err != nil {
		t.Fatal(err)
	}
	old, err := LoadNamedCheckpoint("api/v2")
	if err != nil || old.Session.ID != "legacy" {
		t.Fatalf("old label lost: %#v %v", old, err)
	}
	if _, err := SaveNamedCheckpoint("api/v2", &Session{ID: "updated"}); err != nil {
		t.Fatal(err)
	}
	if list, err := ListNamedCheckpoints(); err != nil || len(list) != 2 {
		t.Fatalf("duplicate legacy record: %d %v", len(list), err)
	}
	if err := DeleteNamedCheckpoint("api/v2"); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNamedCheckpoint("api/v2"); err == nil {
		t.Fatal("old label resurfaced")
	}
	if got, err := LoadNamedCheckpoint("api_v2"); err != nil || got.Session.ID != "other" {
		t.Fatalf("other label lost: %#v %v", got, err)
	}
}

func TestNamedCheckpointRejectsMismatchedRecord(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	if _, err := SaveNamedCheckpoint("target", &Session{ID: "test"}); err != nil {
		t.Fatal(err)
	}
	path := namedCheckpointPath("target")
	if err := os.WriteFile(path, []byte(`{"name":"someone else","session":{"id":"other"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNamedCheckpoint("target"); err == nil {
		t.Error("loaded the wrong record")
	}
	if err := DeleteNamedCheckpoint("target"); err == nil {
		t.Error("deleted the wrong record")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

// TestNamedCheckpointRoundTrip verifies a labeled session snapshot saves and
// restores with full message history, model, and provider intact.
func TestNamedCheckpointRoundTrip(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())

	orig := &Session{
		ID:       "sess-1",
		Model:    "claude-opus-4-8",
		Provider: "anthropic",
		Messages: []Message{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "hi there"},
		},
	}

	cp, err := SaveNamedCheckpoint("my-feature", orig)
	if err != nil {
		t.Fatalf("SaveNamedCheckpoint: %v", err)
	}
	if cp.Name != "my-feature" {
		t.Errorf("name = %q, want my-feature", cp.Name)
	}

	got, err := LoadNamedCheckpoint("my-feature")
	if err != nil {
		t.Fatalf("LoadNamedCheckpoint: %v", err)
	}
	if got.Session == nil {
		t.Fatal("restored session is nil")
	}
	if got.Session.ID != orig.ID {
		t.Errorf("ID = %q, want %q", got.Session.ID, orig.ID)
	}
	if got.Session.Model != orig.Model || got.Session.Provider != orig.Provider {
		t.Errorf("model/provider = %s/%s, want %s/%s",
			got.Session.Model, got.Session.Provider, orig.Model, orig.Provider)
	}
	if len(got.Session.Messages) != len(orig.Messages) {
		t.Fatalf("message count = %d, want %d", len(got.Session.Messages), len(orig.Messages))
	}
	for i := range orig.Messages {
		if got.Session.Messages[i].Role != orig.Messages[i].Role ||
			got.Session.Messages[i].Content != orig.Messages[i].Content {
			t.Errorf("message %d = %+v, want %+v", i, got.Session.Messages[i], orig.Messages[i])
		}
	}
}

// TestNamedCheckpointSnapshotIsImmutable verifies the snapshot is a deep copy:
// mutating the live session after saving does not change the saved checkpoint.
func TestNamedCheckpointSnapshotIsImmutable(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())

	s := &Session{ID: "s", Messages: []Message{{Role: "user", Content: "v1"}}}
	if _, err := SaveNamedCheckpoint("snap", s); err != nil {
		t.Fatal(err)
	}
	// Mutate the live session.
	s.Messages[0].Content = "MUTATED"
	s.Messages = append(s.Messages, Message{Role: "user", Content: "extra"})

	got, err := LoadNamedCheckpoint("snap")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Session.Messages) != 1 || got.Session.Messages[0].Content != "v1" {
		t.Errorf("snapshot was not immutable: %+v", got.Session.Messages)
	}
}

// TestNamedCheckpointOverwriteAndList verifies re-saving a label overwrites it
// and that List/Delete behave.
func TestNamedCheckpointOverwriteAndList(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())

	if _, err := SaveNamedCheckpoint("a", &Session{ID: "a1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveNamedCheckpoint("a", &Session{ID: "a2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveNamedCheckpoint("b", &Session{ID: "b1"}); err != nil {
		t.Fatal(err)
	}

	got, err := LoadNamedCheckpoint("a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Session.ID != "a2" {
		t.Errorf("overwrite failed: got session %q, want a2", got.Session.ID)
	}

	list, err := ListNamedCheckpoints()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 checkpoints, got %d", len(list))
	}

	if err := DeleteNamedCheckpoint("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNamedCheckpoint("a"); err == nil {
		t.Error("expected error loading deleted checkpoint")
	}
}

// TestNamedCheckpointErrors covers nil/empty inputs and missing checkpoints.
func TestNamedCheckpointErrors(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())

	if _, err := SaveNamedCheckpoint("", &Session{}); err == nil {
		t.Error("expected error for empty name")
	}
	if _, err := SaveNamedCheckpoint("x", nil); err == nil {
		t.Error("expected error for nil session")
	}
	if _, err := LoadNamedCheckpoint("missing"); err == nil {
		t.Error("expected error loading missing checkpoint")
	}
}
