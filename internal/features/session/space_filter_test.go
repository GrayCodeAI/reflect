package session

import (
	"testing"

	store "github.com/GrayCodeAI/reflect/internal/session"
)

func spaceFilterEntries() []store.Entry {
	return []store.Entry{
		{ID: "a1", Space: "work", Preview: "fix the parser"},
		{ID: "b2", Space: "personal", Preview: "plan a trip"},
		{ID: "c3", Preview: "work notes"},
	}
}

func entryIDs(entries []store.Entry) []string {
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.ID
	}
	return ids
}

func TestFilterEntriesSpaceGroupExact(t *testing.T) {
	got := FilterEntries(spaceFilterEntries(), "space:work")
	if len(got) != 1 || got[0].ID != "a1" {
		t.Fatalf("space:work = %v, want [a1]", entryIDs(got))
	}
	got = FilterEntries(spaceFilterEntries(), "SPACE:WORK")
	if len(got) != 1 || got[0].ID != "a1" {
		t.Fatalf("SPACE:WORK = %v, want [a1] (case-insensitive group)", entryIDs(got))
	}
	got = FilterEntries(spaceFilterEntries(), "space:")
	if len(got) != 2 {
		t.Fatalf("space: = %v, want the 2 grouped entries", entryIDs(got))
	}
	if got := FilterEntries(spaceFilterEntries(), "space:missing"); len(got) != 0 {
		t.Fatalf("space:missing = %v, want none", entryIDs(got))
	}
}

func TestFilterEntriesSpaceSubstringAndUngroupedUnchanged(t *testing.T) {
	// Plain query matches Space as well as Preview.
	got := FilterEntries(spaceFilterEntries(), "work")
	ids := map[string]bool{}
	for _, e := range got {
		ids[e.ID] = true
	}
	if !ids["a1"] || !ids["c3"] {
		t.Fatalf("query 'work' = %v, want a1 (space) and c3 (preview)", entryIDs(got))
	}
	// Empty query still returns everything, ungrouped included.
	if got := FilterEntries(spaceFilterEntries(), ""); len(got) != 3 {
		t.Fatalf("empty query = %v, want all 3", entryIDs(got))
	}
}
