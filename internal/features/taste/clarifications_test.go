package taste

import (
	"strings"
	"testing"
)

func TestStoreClarificationsRecordLoadMatchAndFormat(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if err := store.RecordClarification("global", ClarificationEntry{
		Question: "Preferred database engine?",
		Answer:   "SQLite",
		Decision: "Use modernc SQLite without CGO",
	}); err != nil {
		t.Fatalf("record global: %v", err)
	}
	if err := store.RecordClarification("myproj", ClarificationEntry{
		Question: "Which authentication mechanism should the API use?",
		Answer:   "JWT bearer tokens",
		Topic:    "auth",
	}); err != nil {
		t.Fatalf("record project: %v", err)
	}
	// Updating the same question should overwrite rather than duplicate.
	if err := store.RecordClarification("myproj", ClarificationEntry{
		Question: "Which authentication mechanism should the API use?",
		Answer:   "OAuth2 + PKCE",
		Topic:    "auth",
	}); err != nil {
		t.Fatalf("update project: %v", err)
	}

	// Ensure clarification store does not pollute profile List().
	profiles, err := store.List()
	if err != nil {
		t.Fatalf("store.List: %v", err)
	}
	if len(profiles) != 0 {
		t.Fatalf("expected clarification files outside profile list, got %v", profiles)
	}

	loaded, err := store.LoadClarifications("myproj")
	if err != nil {
		t.Fatalf("LoadClarifications: %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("got %d entries, want 2 (1 project + 1 global)", len(loaded))
	}
	if loaded[0].Answer != "OAuth2 + PKCE" {
		t.Fatalf("expected updated answer first, got %+v", loaded[0])
	}

	matches := MatchClarifications(loaded, "Add authentication routes for users")
	if len(matches) != 1 || matches[0].Answer != "OAuth2 + PKCE" {
		t.Fatalf("expected auth match, got %+v", matches)
	}

	formatted := FormatClarificationMemory(matches, 5)
	if !strings.Contains(formatted, "<capa_clarification_memory>") || !strings.Contains(formatted, "OAuth2 + PKCE") {
		t.Fatalf("unexpected formatted memory:\n%s", formatted)
	}
}
