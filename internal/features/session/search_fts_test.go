package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	store "github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/sessionquery"
)

// setupFTSSearchFixture saves sessions under a temp state dir and returns a
// sessionquery service over them, installed as the package seam.
func setupFTSSearchFixture(t *testing.T, sessions ...*store.Session) *sessionquery.Service {
	t.Helper()
	root := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", root)
	t.Setenv("REFLECT_SESSION_BACKEND", "")
	sessDir := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.CreatedAt.IsZero() {
			s.CreatedAt = time.Now()
		}
		if s.UpdatedAt.IsZero() {
			s.UpdatedAt = time.Now()
		}
		if err := store.Save(s); err != nil {
			t.Fatalf("save %s: %v", s.ID, err)
		}
	}
	svc, err := sessionquery.NewService(filepath.Join(root, "query.db"), sessDir)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	orig := sessionQueryService
	sessionQueryService = func() (*sessionquery.Service, error) { return svc, nil }
	t.Cleanup(func() { sessionQueryService = orig })
	return svc
}

// FTS indexes tool-result content (linear scan only matches msg.Content),
// so a term that exists only inside a tool result is found via FTS.
func TestSearchSessionsFTSFindsToolResultContent(t *testing.T) {
	setupFTSSearchFixture(t, &store.Session{
		ID: "fts-tool-result-session",
		Messages: []store.Message{
			{Role: "user", ToolResults: []store.ToolResult{{ToolUseID: "t1", Content: "output mentions quixoticzephyr token"}}},
		},
	})

	// The linear scan cannot see this term at all.
	linear, err := store.SearchSessions("quixoticzephyr", 10)
	if err != nil || len(linear) != 0 {
		t.Fatalf("linear baseline = %v (%v), want no matches", linear, err)
	}

	got, err := SearchSessions("quixoticzephyr", 10)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(got) != 1 || got[0].SessionID != "fts-tool-result-session" {
		t.Fatalf("FTS results = %+v, want the tool-result session", got)
	}
	if !strings.Contains(got[0].Preview, "quixoticzephyr") {
		t.Fatalf("preview %q should contain the matched term", got[0].Preview)
	}
}

// When FTS is unavailable (service error), SearchSessions falls back to the
// linear substring scan with identical results.
func TestSearchSessionsFallbackOnServiceError(t *testing.T) {
	setupFTSSearchFixture(t, &store.Session{
		ID: "fts-fallback-session",
		Messages: []store.Message{
			{Role: "user", Content: "the authentication flow chapter"},
		},
	})
	orig := sessionQueryService
	sessionQueryService = func() (*sessionquery.Service, error) { return nil, errors.New("index unavailable") }
	t.Cleanup(func() { sessionQueryService = orig })

	got, err := SearchSessions("authentication", 10)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(got) != 1 || got[0].SessionID != "fts-fallback-session" {
		t.Fatalf("fallback results = %+v, want the saved session", got)
	}
}

// A mid-token substring cannot match the FTS prefix tokenizer; the empty
// FTS result falls back to the linear scan, which finds it.
func TestSearchSessionsFallbackOnEmptyFTS(t *testing.T) {
	setupFTSSearchFixture(t, &store.Session{
		ID: "fts-midtoken-session",
		Messages: []store.Message{
			{Role: "assistant", Content: "the authentication flow chapter"},
		},
	})

	got, err := SearchSessions("uthentic", 10)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(got) != 1 || got[0].SessionID != "fts-midtoken-session" {
		t.Fatalf("mid-token results = %+v, want linear fallback hit", got)
	}
}

// Results beyond one FTS page (50) are paged through the index.
func TestSearchSessionsFTSPagingBeyondOnePage(t *testing.T) {
	msgs := make([]store.Message, 0, 55)
	for i := 0; i < 55; i++ {
		msgs = append(msgs, store.Message{Role: "user", Content: "zebra paging token in every message body"})
	}
	setupFTSSearchFixture(t, &store.Session{ID: "fts-paging-session", Messages: msgs})

	got, err := SearchSessions("zebra", 60)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(got) != 55 {
		t.Fatalf("paged results = %d, want 55", len(got))
	}
}
