package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// G43: Space is an additive omitempty label — it round-trips through the
// JSONL meta line and shows up on Entry, while legacy files without it
// load with Space empty (unchanged behaviour).
func TestSpaceRoundTripJSONLAndEntry(t *testing.T) {
	dir := freshSessionsDir(t)
	s := &Session{
		ID:        "space-roundtrip",
		Model:     "m",
		Space:     "work",
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Messages:  []Message{{Role: "user", Content: "hello spaces"}},
	}
	if err := writeJSONLSession(s, dir, false); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadFromDir(dir, "space-roundtrip")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Space != "work" {
		t.Errorf("loaded Space = %q, want work", loaded.Space)
	}

	entries, err := listFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.ID == "space-roundtrip" {
			found = true
			if e.Space != "work" {
				t.Errorf("Entry.Space = %q, want work", e.Space)
			}
		}
	}
	if !found {
		t.Fatal("entry missing from listFromDir")
	}
}

func TestSpaceLegacyFileLoadsEmpty(t *testing.T) {
	dir := freshSessionsDir(t)
	body := "{\"id\":\"space-legacy\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]," +
		"\"created_at\":\"2026-01-01T00:00:00Z\",\"updated_at\":\"2026-01-01T00:00:00Z\"}\n"
	if err := os.WriteFile(filepath.Join(dir, "space-legacy.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadFromDir(dir, "space-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if s.Space != "" {
		t.Errorf("legacy session Space = %q, want empty", s.Space)
	}
	if got := fileSummary(filepath.Join(dir, "space-legacy.json")).Space; got != "" {
		t.Errorf("legacy Entry.Space = %q, want empty", got)
	}
}
