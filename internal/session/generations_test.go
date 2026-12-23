package session

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestGenerationReadAndExplicitMigration(t *testing.T) {
	state := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", state)
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	source := &Session{ID: "legacy", Model: "old", WorkMode: "review", Spend: Spend{SpentUSD: 1.25}, Messages: []Message{{Role: "user", Content: "original"}}}
	if err := SaveWithZstd(source); err != nil {
		t.Fatal(err)
	}
	flat := jsonlPathForCompressed(source.ID, true)
	before, err := os.ReadFile(flat)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_SESSION_BACKEND", generationMode)
	s, err := Load(source.ID)
	if err != nil || s.WorkMode != "review" || s.SpentUSD != 1.25 || s.Messages[0].Content != "original" {
		t.Fatalf("read: %+v, %v", s, err)
	}
	if entries, err := List(); err != nil || len(entries) != 1 {
		t.Fatalf("list: %+v, %v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(sessionsDir(), ".generations")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read published a store: %v", err)
	}
	if _, err := MigrateSession(source.ID, false); err != nil {
		t.Fatal(err)
	}
	root := generationDir(sessionsDir(), source.ID)
	one := filepath.Join(root, generationName(1, 1))
	first, err := os.ReadFile(one)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateSession(source.ID, false); err != nil {
		t.Fatal(err)
	}
	if es, err := os.ReadDir(root); err != nil || len(es) != 2 {
		t.Fatalf("repeated migration created %+v (%v)", es, err)
	}
	s, err = Load(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.Messages[0].Content = "new generation"
	if err := SaveWithZstd(s); err != nil {
		t.Fatal(err)
	}
	next, err := Load(source.ID)
	if err != nil || next.WorkMode != "review" || next.SpentUSD != 1.25 || next.Messages[0].Content != "new generation" {
		t.Fatalf("second generation: %+v %v", next, err)
	}
	after, err := os.ReadFile(flat)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("source changed during migration")
	}
	retained, err := os.ReadFile(one)
	if err != nil || !bytes.Equal(first, retained) {
		t.Fatal("predecessor changed during save")
	}
	if err := Delete(source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(source.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted generation lookup: %v", err)
	}
	if es, err := List(); err != nil || len(es) != 0 {
		t.Fatalf("deleted session listed: %+v, %v", es, err)
	}
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	original, err := Load(source.ID)
	if err != nil || original.Messages[0].Content != "original" {
		t.Fatalf("default provider source: %+v, %v", original, err)
	}
}

func TestGenerationRejectsStalePublication(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	s := &Session{ID: "race", Messages: []Message{{Role: "user", Content: "one"}}}
	if err := Save(s); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_SESSION_BACKEND", generationMode)
	old, err := Load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_SESSION_BACKEND", "jsonl")
	s.Messages[0].Content = "two"
	if err := Save(s); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_SESSION_BACKEND", generationMode)
	if err := Save(old); !errors.Is(err, ErrWriteConflict) {
		t.Fatalf("stale source save: %v", err)
	}
	a, err := Load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	a.Model, b.Model = "a", "b"
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, writer := range []*Session{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); results <- Save(writer) }()
	}
	wg.Wait()
	close(results)
	var successes, conflicts int
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrWriteConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("got %d successes, %d conflicts", successes, conflicts)
	}
	if es, err := os.ReadDir(generationDir(sessionsDir(), s.ID)); err != nil || len(es) != 2 {
		t.Fatalf("exclusive publication left %+v, %v", es, err)
	}
}

func TestGenerationHighestFailsClosed(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", generationMode)
	s := &Session{ID: "invalid", Messages: []Message{{Role: "user", Content: "old"}}}
	if err := Save(s); err != nil {
		t.Fatal(err)
	}
	s.Messages[0].Content = "latest"
	if err := Save(s); err != nil {
		t.Fatal(err)
	}
	root := generationDir(sessionsDir(), s.ID)
	latest := filepath.Join(root, generationName(1, 2))
	raw, err := os.ReadFile(latest)
	if err != nil {
		t.Fatal(err)
	}
	damaged := bytes.Replace(raw, []byte(`"sha256":"`), []byte(`"sha256":"0`), 1)
	if bytes.Equal(raw, damaged) {
		t.Fatal("test did not damage payload")
	}
	if err := os.WriteFile(latest, damaged, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(s.ID); err == nil {
		t.Fatal("corrupt generation fell back to predecessor")
	}
	if err := Save(s); err == nil {
		t.Fatal("write overwrote corrupt selection")
	}
	if err := os.WriteFile(latest, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, generationName(2, 1)), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(s.ID); err == nil {
		t.Fatal("future generation fell back to v1")
	}
	if _, err := MigrateSession(s.ID, false); err == nil {
		t.Fatal("future generation was migrated")
	}
}

func TestGenerationMigrationRejectsDamagedOrFutureSource(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", generationMode)
	if err := os.MkdirAll(sessionsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for id, raw := range map[string]string{
		"broken":  "{\"type\":\"session_meta\"}\n{\"role\":\"user\",\"content\":",
		"unknown": "{\"type\":\"session_meta\"}\n{\"type\":\"upcoming.record\"}\n",
		"future":  "{\"type\":\"session_meta\",\"format_version\":42}\n",
	} {
		if err := os.WriteFile(jsonlPathFor(id), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := MigrateSession(id, false); err == nil {
			t.Fatalf("migration accepted %s", id)
		}
		if _, err := os.Stat(generationDir(sessionsDir(), id)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rejected source %s was published: %v", id, err)
		}
	}
}

func TestGenerationMigratesSQLiteWithoutChangingSource(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", "sqlite")
	want := &Session{ID: "sqlite-source", Messages: []Message{{Role: "user", Content: "sqlite"}}}
	if err := Save(want); err != nil {
		t.Fatal(err)
	}
	rev := want.StoredRevision()
	t.Setenv("REFLECT_SESSION_BACKEND", generationMode)
	got, err := Load(want.ID)
	if err != nil || got.Messages[0].Content != "sqlite" {
		t.Fatalf("SQLite source read: %+v %v", got, err)
	}
	if es, err := List(); err != nil || len(es) != 1 {
		t.Fatalf("SQLite source discovery: %+v %v", es, err)
	}
	if _, err := os.Stat(generationDir(sessionsDir(), want.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read published: %v", err)
	}
	if _, err := MigrateSession(want.ID, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLECT_SESSION_BACKEND", "sqlite")
	db, err := openExistingSessionDB(context.Background(), sessionsDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s, err := loadSQLiteSnapshot(context.Background(), db, want.ID, true)
	if err != nil || s.StoredRevision() != rev {
		t.Fatalf("SQLite source revision changed %+v %v", s, err)
	}
}
