package automemory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(t.TempDir())
}

func TestUnindexedTopicSlugs(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Add("indexed-one", "Indexed", "in the index", "body"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	// Hand-created topic file with no index line: an orphan.
	orphanPath := s.TopicPath("hand-made")
	if err := os.MkdirAll(filepath.Dir(orphanPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanPath, []byte("# Hand Made\n\norphan body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	orphans, err := s.UnindexedTopicSlugs()
	if err != nil {
		t.Fatalf("UnindexedTopicSlugs: %v", err)
	}
	if len(orphans) != 1 || orphans[0] != "hand-made" {
		t.Fatalf("orphans = %v, want [hand-made]", orphans)
	}
	// The orphan is still readable by slug (pre-existing Get contract).
	if _, body, err := s.Get("hand-made"); err != nil || !strings.Contains(body, "orphan body") {
		t.Fatalf("Get(hand-made) body=%q err=%v", body, err)
	}
	// Empty store: no orphans, no error.
	empty := newTestStore(t)
	orphans, err = empty.UnindexedTopicSlugs()
	if err != nil || len(orphans) != 0 {
		t.Fatalf("empty store orphans = %v, %v", orphans, err)
	}
}

func TestStoreAddListGetPatchRemove(t *testing.T) {
	s := newTestStore(t)

	entry, err := s.Add("go-style", "Go Style", "Prefer table tests in this repo", "Always use table-driven tests.")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if entry.Slug != "go-style" {
		t.Fatalf("entry = %+v", entry)
	}
	if _, err := os.Stat(s.TopicPath("go-style")); err != nil {
		t.Fatalf("topic file missing: %v", err)
	}

	entries, err := s.List()
	if err != nil || len(entries) != 1 || entries[0].Summary != "Prefer table tests in this repo" {
		t.Fatalf("List = %+v, %v", entries, err)
	}

	got, body, err := s.Get("go-style")
	if err != nil || got.Title != "Go Style" || !strings.Contains(body, "table-driven") {
		t.Fatalf("Get = %+v body=%q err=%v", got, body, err)
	}

	newSummary := "Prefer table tests; run gofmt"
	newBody := "Always gofmt before committing."
	if _, err := s.Patch("go-style", Patch{Summary: &newSummary, Content: &newBody}); err != nil {
		t.Fatalf("Patch: %v", err)
	}
	got, body, err = s.Get("go-style")
	if err != nil || got.Summary != newSummary || !strings.Contains(body, "gofmt") {
		t.Fatalf("after Patch Get = %+v body=%q err=%v", got, body, err)
	}

	if err := s.Remove("go-style"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(s.TopicPath("go-style")); !os.IsNotExist(err) {
		t.Fatalf("topic file should be gone, stat err = %v", err)
	}
	entries, _ = s.List()
	if len(entries) != 0 {
		t.Fatalf("List after Remove = %+v, want empty", entries)
	}
	if _, _, err := s.Get("go-style"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get removed = %v, want ErrNotFound", err)
	}
}

func TestStoreAddErrors(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Add("Bad Slug!", "T", "summary", "body"); err == nil {
		t.Fatal("expected invalid slug error")
	}
	if _, err := s.Add("../escape", "T", "summary", "body"); err == nil {
		t.Fatal("expected path-traversal slug error")
	}
	long := strings.Repeat("x", MaxSummaryRunes+10)
	if _, err := s.Add("ok-slug", "T", long, "body"); err == nil {
		t.Fatal("expected overlong summary error (no silent truncation)")
	}
	if _, err := s.Add("ok-slug", "T", "summary", "body"); err != nil {
		t.Fatalf("Add ok: %v", err)
	}
	if _, err := s.Add("ok-slug", "T", "summary", "body"); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate Add = %v, want ErrExists", err)
	}
	if _, err := s.Patch("missing", Patch{Summary: strPtr("x")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Patch missing = %v, want ErrNotFound", err)
	}
}

func strPtr(v string) *string { return &v }

// TestStoreIndexOverflowForcesConsolidation proves overflow is an
// explicit error with nothing persisted and nothing evicted.
func TestStoreIndexOverflowForcesConsolidation(t *testing.T) {
	s := newTestStore(t)
	s.MaxIndexTokens = 15
	s.MaxIndexLines = 200

	_, err := s.Add("first-topic", "First Topic", "a reasonably long summary here", "body one")
	if err == nil {
		t.Fatal("expected overflow error for first add over tiny budget")
	}
	if !errors.Is(err, ErrIndexOverflow) {
		t.Fatalf("err = %v, want ErrIndexOverflow", err)
	}
	if !strings.Contains(err.Error(), "consolidate") {
		t.Fatalf("overflow error should instruct consolidation, got: %v", err)
	}
	// Nothing persisted: no topic file, no index entry.
	if _, statErr := os.Stat(s.TopicPath("first-topic")); !os.IsNotExist(statErr) {
		t.Fatalf("topic must not be persisted on overflow, stat err = %v", statErr)
	}
	entries, _ := s.List()
	if len(entries) != 0 {
		t.Fatalf("index entries after overflow = %+v, want none", entries)
	}
}

// TestStoreOverflowKeepsExistingEntries proves a failed add does not
// evict or alter previously stored entries.
func TestStoreOverflowKeepsExistingEntries(t *testing.T) {
	s := newTestStore(t)
	s.MaxIndexTokens = 20

	if _, err := s.Add("keep-me", "Keep", "short", "important body"); err != nil {
		t.Fatalf("Add keep-me: %v", err)
	}
	if _, err := s.Add("second-one", "Second One", "another summary that pushes over", "body two"); err == nil {
		t.Fatal("expected overflow on second add")
	}
	_, body, err := s.Get("keep-me")
	if err != nil || !strings.Contains(body, "important body") {
		t.Fatalf("existing entry must survive overflow untouched: body=%q err=%v", body, err)
	}
}

func TestStoreLoadForPromptOverBudgetIsExplicitError(t *testing.T) {
	s := newTestStore(t)
	s.MaxIndexTokens = 10
	path := s.IndexPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# Memory Index\n\n- [T](topics/t.md) — a summary that is definitely over ten tokens of budget\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadForPrompt(); !errors.Is(err, ErrIndexOverflow) {
		t.Fatalf("LoadForPrompt over budget = %v, want ErrIndexOverflow (no silent truncation)", err)
	}
}

func TestStorePreservesNonEntryLines(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Add("alpha", "Alpha", "first", "body"); err != nil {
		t.Fatal(err)
	}
	// Simulate a hand edit adding a note line to the index.
	raw, _ := s.LoadIndexRaw()
	raw += "\nHand note: keep this line.\n"
	if err := os.WriteFile(s.IndexPath(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("beta", "Beta", "second", "body"); err != nil {
		t.Fatal(err)
	}
	raw, _ = s.LoadIndexRaw()
	if !strings.Contains(raw, "Hand note: keep this line.") {
		t.Fatalf("non-entry line lost on rewrite:\n%s", raw)
	}
}
