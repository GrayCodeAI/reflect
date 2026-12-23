package session

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
)

func TestSQLiteDurableSessionJournal(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "sqlite")
	cwd := t.TempDir()
	large := strings.Repeat("journal data ", 200)
	data, err := json.Marshal(eventlog.Message{Role: "user", Content: large})
	if err != nil {
		t.Fatal(err)
	}
	want := &Session{
		ID: "sqlite-one", WorkMode: "review", Spend: Spend{SpentUSD: 1.25}, ParentSessionID: "parent", DelegationDepth: 2, Fence: "42", CWD: cwd, Model: "model",
		Messages: []Message{{Role: "user", Content: "persisted message"}},
		Events:   []eventlog.WireEvent{{Type: eventlog.UserMessage, Seq: 1, Data: data}},
	}
	if err := Save(want); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(jsonlPathFor(want.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SQLite-only save created JSONL: %v", err)
	}
	got, err := Load(want.ID)
	if err != nil || got.WorkMode != "review" || got.SpentUSD != 1.25 || got.Fence != want.Fence || got.ParentSessionID != want.ParentSessionID ||
		got.DelegationDepth != want.DelegationDepth || !reflect.DeepEqual(got.Messages, want.Messages) || !reflect.DeepEqual(got.Events, want.Events) {
		t.Fatalf("Load returned %+v, %v", got, err)
	}
	latest, err := LoadLatestForCWD(cwd)
	if err != nil || latest.ID != want.ID {
		t.Fatalf("latest returned %+v, %v", latest, err)
	}
	entries, err := List()
	if err != nil || len(entries) != 1 || entries[0].Preview != want.Messages[0].Content {
		t.Fatalf("List returned %+v, %v", entries, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(sessionsDir(), ".segments", "reflect.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	var mode, typ string
	var seq, codec int
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode %q (%v)", mode, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT seq,type,codec FROM session_events WHERE session_id=?", want.ID).Scan(&seq, &typ, &codec); err != nil || seq != 1 || typ != string(eventlog.UserMessage) || codec != 1 {
		t.Fatalf("event row %d %q %d (%v)", seq, typ, codec, err)
	}
	want.Messages[0].Content = "new value"
	if err := Save(want); err != nil {
		t.Fatal(err)
	}
	if err := Save(got); !errors.Is(err, ErrWriteConflict) {
		t.Fatalf("stale write returned %v", err)
	}
	if sess, err := Load(want.ID); err != nil || sess.Messages[0].Content != "new value" {
		t.Fatalf("winning revision: %+v, %v", sess, err)
	}
	child, err := ForkAtEvent(want.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := Load(child.ID); err != nil || len(c.Events) != 2 || c.Events[1].Type != eventlog.SessionEndSeed {
		t.Fatalf("reopened fork %+v, %v", c, err)
	}
	if err := RenameInDir(sessionsDir(), child.ID, "fork-renamed"); err != nil {
		t.Fatal(err)
	}
	if c, err := Load("fork-renamed"); err != nil || c.ID != "fork-renamed" || len(c.Events) != 2 || len(c.Messages) != 1 {
		t.Fatalf("renamed fork %+v, %v", c, err)
	}
	if _, err := Load(child.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("renamed source lookup returned %v", err)
	}
	if err := Delete(want.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(want.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted lookup returned %v", err)
	}
	if err := Delete(want.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repeated delete returned %v", err)
	}
}

func TestSQLiteConcurrentFirstSaves(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "sqlite")
	const count = 8
	start := make(chan struct{})
	errs := make(chan error, count)
	for i := range count {
		go func() {
			<-start
			errs <- Save(&Session{ID: fmt.Sprintf("concurrent-%d", i)})
		}()
	}
	close(start)
	for range count {
		if err := <-errs; err != nil {
			t.Errorf("concurrent save failed: %v", err)
		}
	}
	if entries, err := List(); err != nil || len(entries) != count {
		t.Fatalf("list after concurrent saves: %d, %v", len(entries), err)
	}
}

func TestSQLiteImportsFilesOnce(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	compressed := &Session{ID: "compressed", Messages: []Message{{Role: "user", Content: "from compressed file"}}}
	if err := SaveWithZstd(compressed); err != nil {
		t.Fatal(err)
	}
	plain := &Session{ID: "plain", Messages: []Message{{Role: "user", Content: "from plain file"}}}
	if err := Save(plain); err != nil {
		t.Fatal(err)
	}
	legacy := &Session{ID: "legacy", Messages: []Message{{Role: "user", Content: "from legacy file"}}}
	raw, _ := json.Marshal(legacy)
	if err := os.WriteFile(legacyPathFor(legacy.ID), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_SESSION_BACKEND", "sqlite")
	if es, err := List(); err != nil || len(es) != 3 {
		t.Fatalf("discovery %+v, %v", es, err)
	}
	if stored, err := SQLiteInventory(context.Background(), sessionsDir()); err != nil || len(stored) != 0 {
		t.Fatalf("listing imported %+v, %v", stored, err)
	}
	if res, err := MigrateSession(legacy.ID, false); err != nil || res.FromVersion != 0 || res.SizeBytes == 0 {
		t.Fatalf("migrate returned %+v, %v", res, err)
	}
	for _, want := range []*Session{compressed, plain, legacy} {
		got, err := Load(want.ID)
		if err != nil || !reflect.DeepEqual(got.Messages, want.Messages) || got.StoredRevision() == "" {
			t.Fatalf("import %s: %+v, %v", want.ID, got, err)
		}
	}
	before, err := os.ReadFile(legacyPathFor(legacy.ID))
	if err != nil || string(before) != string(raw) {
		t.Fatalf("legacy source modified: %s, %v", before, err)
	}
	if err := Delete(legacy.ID); err != nil {
		t.Fatal(err)
	}
	// An importer that read the file before deletion cannot resurrect it.
	db, err := openSessionDB(context.Background(), sessionsDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := sqliteSave(context.Background(), db, legacy, true); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(legacy.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted import: %v", err)
	}
}

func TestSQLiteConcurrentFirstOpenAcrossProcesses(t *testing.T) {
	if id := os.Getenv("REFLECT_TEST_SQLITE_WRITER"); id != "" {
		if _, err := os.Stdout.Write([]byte("ready\n")); err != nil {
			t.Fatal(err)
		}
		if _, err := bufio.NewReader(os.Stdin).ReadByte(); err != nil {
			t.Fatal(err)
		}
		if err := Save(&Session{ID: id}); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "sqlite")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var children []*exec.Cmd
	var writers []io.WriteCloser
	var logs []*bytes.Buffer
	for i := range 4 {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSQLiteConcurrentFirstOpenAcrossProcesses$")
		cmd.Env = append(os.Environ(), fmt.Sprintf("REFLECT_TEST_SQLITE_WRITER=writer-%d", i))
		log := new(bytes.Buffer)
		cmd.Stderr = log
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(out)
		if line, err := r.ReadString('\n'); err != nil || line != "ready\n" {
			t.Fatalf("child start: %q, %v", line, err)
		}
		children = append(children, cmd)
		writers = append(writers, in)
		logs = append(logs, log)
	}
	for _, w := range writers {
		if _, err := w.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()
	}
	for i, cmd := range children {
		if err := cmd.Wait(); err != nil {
			t.Errorf("writer %d: %v (%s)", i, err, logs[i].String())
		}
	}
	if entries, err := List(); err != nil || len(entries) != len(children) {
		t.Fatalf("after concurrent publication: %d sessions, err=%v", len(entries), err)
	}
}

func TestSQLiteRefusesForeignDatabaseBeforeSwitchingJournal(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "sqlite")
	dir := filepath.Join(sessionsDir(), ".segments")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "reflect.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE unrelated(value TEXT); PRAGMA user_version=1;"); err != nil {
		t.Fatal(err)
	}
	if err := Save(&Session{ID: "should-refuse"}); err == nil {
		t.Fatal("accepted a foreign SQLite schema")
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("foreign journal mode %q, %v", mode, err)
	}
}
