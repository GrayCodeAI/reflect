package session

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// crashedWAL leaves behind the WAL of a process that died after records.
func crashedWAL(t *testing.T, id string, records ...Message) string {
	t.Helper()
	wal, err := NewWAL(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range records {
		if err := wal.Append(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	return wal.path
}

func contents(messages []Message) []string {
	var out []string
	for _, msg := range messages {
		out = append(out, msg.Role+": "+msg.Content)
	}
	return out
}

// A save removes the WAL, so the one a later turn starts holds only what was
// said since. A crash in that turn must not cost the turns before it.
func TestRecoverFromWALKeepsSavedHistory(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	saved := &Session{ID: "crashed", Model: "m", Provider: "p", CWD: "/work", Name: "Login page", Messages: []Message{
		{Role: "user", Content: "add a login page"},
		{Role: "assistant", Content: "The login page is done."},
	}}
	if err := Save(saved); err != nil {
		t.Fatal(err)
	}
	crashedWAL(t, "crashed", Message{Role: "user", Content: "now add logout"}, Message{Role: "assistant", Content: "Logout is done."})

	got, err := RecoverFromWAL("crashed")
	if err != nil || got == nil {
		t.Fatalf("RecoverFromWAL() = %v, %v", got, err)
	}
	want := []string{"user: add a login page", "assistant: The login page is done.", "user: now add logout", "assistant: Logout is done."}
	if have := contents(got.Messages); !slices.Equal(have, want) {
		t.Errorf("recovered messages = %q, want %q", have, want)
	}
	if got.Model != "m" || got.CWD != "/work" || got.Name != "Login page" {
		t.Errorf("recovery lost the session's metadata: %+v", got)
	}
}

// The WAL outlives a save that finished after the next prompt was sent.
func TestRecoverFromWALAddsOnlyUnsavedTurns(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	result := func(id, output string) Message {
		return Message{Role: "user", ToolResults: []ToolResult{{ToolUseID: id, Content: output}}}
	}
	saved := []Message{
		{Role: "user", Content: "continue"},
		{Role: "assistant", ToolUse: []ToolCall{{ID: "call_0", Name: "Bash"}}},
		result("call_0", "clean"),
		{Role: "assistant", Content: "Step 1 is done."},
	}
	if err := Save(&Session{ID: "crashed", Messages: saved}); err != nil {
		t.Fatal(err)
	}
	unsaved := []Message{
		{Role: "user", Content: "continue"},
		result("call_0", "clean"),
		{Role: "assistant", Content: "Step 2 is done."},
		{Role: "user", Content: "continue"},
	}
	crashedWAL(t, "crashed", append([]Message{saved[0], saved[2], saved[3]}, unsaved...)...)

	got, err := RecoverFromWAL("crashed")
	if err != nil || got == nil {
		t.Fatalf("RecoverFromWAL() = %v, %v", got, err)
	}
	if want := append(saved, unsaved...); !reflect.DeepEqual(got.Messages, want) {
		t.Errorf("recovered messages = %+v, want %+v", got.Messages, want)
	}
}

func TestRecoverInterruptedFoldsWALIntoSavedSession(t *testing.T) {
	dir := setTestSessionsDir(t, t.TempDir())
	if err := Save(&Session{ID: "crashed", Messages: []Message{{Role: "user", Content: "one"}, {Role: "assistant", Content: "two"}}}); err != nil {
		t.Fatal(err)
	}
	wal := crashedWAL(t, "crashed", Message{Role: "user", Content: "three"}, Message{Role: "assistant", Content: "four"})
	current := crashedWAL(t, "current", Message{Role: "user", Content: "mine"})

	RecoverInterrupted("current")

	got, err := Load("crashed")
	if err != nil {
		t.Fatal(err)
	}
	if have, want := contents(got.Messages), []string{"user: one", "assistant: two", "user: three", "assistant: four"}; !slices.Equal(have, want) {
		t.Errorf("session file after recovery = %q, want %q", have, want)
	}
	if _, err := os.Stat(wal); !os.IsNotExist(err) {
		t.Errorf("recovered WAL still exists: %v", err)
	}
	if _, err := os.Stat(current); err != nil {
		t.Errorf("the running session's WAL was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "current.jsonl")); !os.IsNotExist(err) {
		t.Errorf("the running session was saved from its WAL: %v", err)
	}
}

func TestRecoverInterruptedKeepsWALItCannotSave(t *testing.T) {
	dir := setTestSessionsDir(t, t.TempDir())
	wal := crashedWAL(t, "newer", Message{Role: "user", Content: "one"}, Message{Role: "assistant", Content: "two"})
	// A session file from a newer Reflect cannot be read, let alone replaced.
	file := filepath.Join(dir, "newer.jsonl")
	header := `{"type":"session_meta","id":"newer","format_version":99}` + "\n"
	if err := os.WriteFile(file, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}

	RecoverInterrupted("")

	if data, err := os.ReadFile(file); err != nil || string(data) != header {
		t.Errorf("unreadable session file was replaced: %q, %v", data, err)
	}
	if _, err := os.Stat(wal); err != nil {
		t.Errorf("the only copy of the crashed turn was removed: %v", err)
	}
}
