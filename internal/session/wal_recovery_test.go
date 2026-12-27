package session

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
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

func TestResumeSessionAddsUnsavedTurn(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	if err := Save(&Session{ID: "crashed", Messages: []Message{{Role: "user", Content: "one"}, {Role: "assistant", Content: "two"}}}); err != nil {
		t.Fatal(err)
	}
	wal := crashedWAL(t, "crashed", Message{Role: "user", Content: "three"}, Message{Role: "assistant", Content: "four"})

	got, _, err := ResumeSession("crashed")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"user: one", "assistant: two", "user: three", "assistant: four"}
	if have := contents(got.Messages); !slices.Equal(have, want) {
		t.Errorf("resumed messages = %q, want %q", have, want)
	}
	stored, err := Load("crashed")
	if err != nil {
		t.Fatal(err)
	}
	if have := contents(stored.Messages); !slices.Equal(have, want) {
		t.Errorf("session file = %q, want %q", have, want)
	}
	if _, err := os.Stat(wal); !os.IsNotExist(err) {
		t.Errorf("resumed WAL still exists: %v", err)
	}
}

// Every frontend that continues a session takes its lock through this call and
// then loads it. Its next turn must not go in front of the one the crash cut off.
func TestAcquireExistingLockAddsUnsavedTurn(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	if err := Save(&Session{ID: "crashed", Messages: []Message{{Role: "user", Content: "one"}, {Role: "assistant", Content: "two"}}}); err != nil {
		t.Fatal(err)
	}
	crashedWAL(t, "crashed", Message{Role: "user", Content: "three"}, Message{Role: "assistant", Content: "four"})

	writer, err := AcquireExistingLock("crashed")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	got, err := Load("crashed")
	if err != nil {
		t.Fatal(err)
	}
	if have, want := contents(got.Messages), []string{"user: one", "assistant: two", "user: three", "assistant: four"}; !slices.Equal(have, want) {
		t.Errorf("messages after taking over the session = %q, want %q", have, want)
	}
}

func TestRecoveryDoesNotMakeASessionTheLatest(t *testing.T) {
	dir := setTestSessionsDir(t, t.TempDir())
	cwd := t.TempDir()
	if err := Save(&Session{ID: "crashed", CWD: cwd, Messages: []Message{{Role: "user", Content: "one"}}}); err != nil {
		t.Fatal(err)
	}
	wal := crashedWAL(t, "crashed", Message{Role: "user", Content: "two"})
	lastWeek := time.Now().Add(-7 * 24 * time.Hour)
	for _, path := range []string{wal, filepath.Join(dir, "crashed.jsonl")} {
		if err := os.Chtimes(path, lastWeek, lastWeek); err != nil {
			t.Fatal(err)
		}
	}
	if err := Save(&Session{ID: "yesterday", CWD: cwd, Messages: []Message{{Role: "user", Content: "three"}}}); err != nil {
		t.Fatal(err)
	}

	RecoverInterrupted("")

	latest, err := LoadLatestForCWD(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if latest.ID != "yesterday" {
		t.Errorf("latest session = %s, want yesterday", latest.ID)
	}
}

func TestResumeSessionLeavesOpenWriterAndJournalAlone(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	lock, err := AcquireLock("live")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	path := crashedWAL(t, "live", Message{Role: "user", Content: "unsaved"})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResumeSession("live"); err == nil {
		t.Fatal("recovery claimed an active session")
	}
	if after, err := os.ReadFile(path); err != nil || !slices.Equal(before, after) {
		t.Fatalf("recovery disturbed a live journal: %q %v", after, err)
	}
}

func TestNewSessionAndForkRespectUnsavedJournal(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	path := crashedWAL(t, "work", Message{Role: "user", Content: "unpublished"})
	if err := CheckNewID("work"); err == nil {
		t.Fatal("treated a session with only a journal as new")
	}
	if _, lock, err := OpenForkSnapshotAs(&Session{ID: "parent"}, "work"); err == nil {
		lock.Release()
		t.Fatal("fork ignored unsaved work")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	s, _, err := ResumeSession("work")
	if err != nil || len(s.Messages) != 1 || s.Messages[0].Content != "unpublished" {
		t.Fatalf("recovery returned %v, %v", s, err)
	}
}

func TestInterruptedBatchWithReusedIDsReportsOnlyPendingCalls(t *testing.T) {
	s := &Session{Messages: []Message{
		{Role: "assistant", ToolUse: []ToolCall{{ID: "a", Name: "Read"}}},
		{Role: "user", ToolResults: []ToolResult{{ToolUseID: "a", Content: "old"}}},
		{Role: "user", Content: "another task"},
		{Role: "assistant", ToolUse: []ToolCall{{ID: "a", Name: "Bash"}, {ID: "b", Name: "Write"}}},
		{Role: "user", ToolResults: []ToolResult{{ToolUseID: "b", Content: "new"}}},
	}}
	if kind, name, id := s.interruption(); kind != InterruptionToolError || name != "Bash" || id != "a" {
		t.Fatalf("got %s %s %s, want an interruption in Bash a", kind, name, id)
	}
	if pending := findUnresolvedTools(s.Messages); !slices.Equal(pending, []string{"Bash"}) || s.RecoveryWarning() == "" {
		t.Fatalf("wrong warning or pending tools: %q, %q", pending, s.RecoveryWarning())
	}
}
