package session

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func newTestWAL(t *testing.T) (*WAL, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	return &WAL{f: f, path: path, id: "test"}, path
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	s := bufio.NewScanner(f)
	for s.Scan() {
		n++
	}
	return n
}

func TestBatchedWAL_Append(t *testing.T) {
	wal, path := newTestWAL(t)
	bw := NewBatchedWAL(wal)

	for i := 0; i < 3; i++ {
		if err := bw.Append(Message{Role: "user", Content: "msg"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	if n := countLines(t, path); n != 3 {
		t.Fatalf("expected 3 lines, got %d", n)
	}
}

func TestBatchedWAL_AutoFlush(t *testing.T) {
	wal, path := newTestWAL(t)
	bw := NewBatchedWAL(wal)

	for i := 0; i < 12; i++ {
		if err := bw.Append(Message{Role: "user", Content: "msg"}); err != nil {
			t.Fatal(err)
		}
	}
	// First 10 should have auto-flushed; remaining 2 still buffered.
	if n := countLines(t, path); n != 10 {
		t.Fatalf("expected 10 auto-flushed lines, got %d", n)
	}
	bw.Flush()
	if n := countLines(t, path); n != 12 {
		t.Fatalf("expected 12 total lines, got %d", n)
	}
}

func TestBatchedWAL_Close(t *testing.T) {
	wal, path := newTestWAL(t)
	bw := NewBatchedWAL(wal)

	for i := 0; i < 5; i++ {
		if err := bw.Append(Message{Role: "assistant", Content: "hi"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := bw.Close(); err != nil {
		t.Fatal(err)
	}
	if n := countLines(t, path); n != 5 {
		t.Fatalf("expected 5 lines after close, got %d", n)
	}
}

// A save empties the log, unless a message came while it was running.
func TestSessionWALHoldsWhatNoSaveHas(t *testing.T) {
	setTestSessionsDir(t, t.TempDir())
	wal := NewSessionWAL("new", "m", "p", "/work")
	logged := func() []string {
		t.Helper()
		_, messages, err := readWAL(filepath.Join(sessionsDir(), "new.wal"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return contents(messages)
	}
	say := func(content string) {
		t.Helper()
		if err := wal.Append(Message{Role: "user", Content: content}); err != nil {
			t.Fatal(err)
		}
		if err := wal.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	if ids := CheckForRecovery(); len(ids) != 0 {
		t.Errorf("a session without a message left a log: %v", ids)
	}
	say("first")
	if s, err := RecoverFromWAL("new"); err != nil || s == nil || s.Model != "m" || s.CWD != "/work" {
		t.Errorf("a session that was never saved recovers as %+v, %v", s, err)
	}
	mark := wal.Mark()
	say("second")
	wal.RemoveSaved(mark)
	if got := logged(); !slices.Equal(got, []string{"user: first", "user: second"}) {
		t.Errorf("after a save without the last message the log has %q", got)
	}
	if err := wal.Append(Message{Role: "user", Content: "third"}); err != nil { // not on disk yet
		t.Fatal(err)
	}
	wal.RemoveSaved(wal.Mark())
	if ids := CheckForRecovery(); len(ids) != 0 {
		t.Errorf("after a save of everything there is still a log: %v", ids)
	}
	say("fourth")
	if got := logged(); !slices.Equal(got, []string{"user: fourth"}) {
		t.Errorf("after the next message the log has %q", got)
	}
}
