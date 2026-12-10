package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/sessionquery"
)

func stubPickerFTS(t *testing.T, fn func(ctx context.Context, q string) ([]string, error)) {
	t.Helper()
	orig := sessionPickerFTSSearch
	sessionPickerFTSSearch = fn
	t.Cleanup(func() { sessionPickerFTSSearch = orig })
}

func pickerEntryIDs(entries []session.Entry) []string {
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	return ids
}

func pickerTestModel() *chatModel {
	m := newTestChatModel()
	m.sessionPickerOpen = true
	m.sessionPickerEntries = []session.Entry{
		{ID: "session-alpha", Preview: "alpha planning notes", UpdatedAt: time.Now()},
		{ID: "session-beta", Preview: "beta release checklist", UpdatedAt: time.Now()},
		{ID: "session-gamma", Preview: "gamma other topic", UpdatedAt: time.Now()},
	}
	return m
}

// A body-only FTS match (term absent from every entry's ID/preview/CWD)
// surfaces the session in the picker after substring results.
func TestSessionPickerFilterAppendsFTSBodyMatches(t *testing.T) {
	stubPickerFTS(t, func(context.Context, string) ([]string, error) {
		return []string{"session-beta"}, nil
	})
	m := pickerTestModel()
	m.sessionPickerInput = "needleterm"
	m.applySessionPickerFilter()
	if got := pickerEntryIDs(m.sessionPickerFiltered); len(got) != 1 || got[0] != "session-beta" {
		t.Fatalf("filtered = %v, want [session-beta] via FTS", got)
	}
}

// Substring ranking is preserved exactly; FTS-only hits append after it and
// duplicates are not re-added.
func TestSessionPickerFilterPreservesSubstringRankingThenFTS(t *testing.T) {
	stubPickerFTS(t, func(context.Context, string) ([]string, error) {
		return []string{"session-beta", "session-alpha", "session-missing"}, nil
	})
	m := pickerTestModel()
	m.sessionPickerInput = "alpha"
	m.applySessionPickerFilter()
	got := pickerEntryIDs(m.sessionPickerFiltered)
	if len(got) != 2 || got[0] != "session-alpha" || got[1] != "session-beta" {
		t.Fatalf("filtered = %v, want [session-alpha session-beta]", got)
	}
}

// FTS failure (unavailable index) leaves the historical substring
// behaviour untouched.
func TestSessionPickerFilterFallsBackOnFTSError(t *testing.T) {
	stubPickerFTS(t, func(context.Context, string) ([]string, error) {
		return nil, errors.New("index unavailable")
	})
	m := pickerTestModel()
	m.sessionPickerInput = "alpha"
	m.applySessionPickerFilter()
	if got := pickerEntryIDs(m.sessionPickerFiltered); len(got) != 1 || got[0] != "session-alpha" {
		t.Fatalf("filtered = %v, want substring-only [session-alpha]", got)
	}
}

// "space:" group queries keep pure substring semantics and never consult
// FTS (the body index would match the word "space" in message text).
func TestSessionPickerFilterSpaceQuerySkipsFTS(t *testing.T) {
	called := false
	stubPickerFTS(t, func(context.Context, string) ([]string, error) {
		called = true
		return []string{"session-beta"}, nil
	})
	m := pickerTestModel()
	m.sessionPickerInput = "space:work"
	m.applySessionPickerFilter()
	if called {
		t.Fatal("FTS consulted for a space: query")
	}
	if len(m.sessionPickerFiltered) != 0 {
		t.Fatalf("filtered = %v, want none (no entry in space work)", pickerEntryIDs(m.sessionPickerFiltered))
	}
}

// End-to-end over a real temp FTS index: the indexed body term (inside a
// tool result, invisible to entry substring fields) finds the session
// through the same svc.DB().Search path the picker uses.
func TestSessionPickerFilterRealFTSIndex(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REFLECT_STATE_DIR", root)
	t.Setenv("REFLECT_SESSION_BACKEND", "")
	sessDir := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sess := &session.Session{
		ID:        "session-realfts",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
		Messages: []session.Message{
			{Role: "user", ToolResults: []session.ToolResult{{ToolUseID: "t1", Content: "deepbodyterm output"}}},
		},
	}
	if err := session.Save(sess); err != nil {
		t.Fatalf("save: %v", err)
	}
	svc, err := sessionquery.NewService(filepath.Join(root, "query.db"), sessDir)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if _, err := svc.Indexer().SyncAll(context.Background()); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	stubPickerFTS(t, func(ctx context.Context, q string) ([]string, error) {
		res, err := svc.DB().Search(ctx, sessionquery.SearchParams{Query: q, Limit: 50})
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, match := range res.Matches {
			ids = append(ids, match.SessionID)
		}
		return ids, nil
	})

	m := pickerTestModel()
	m.sessionPickerEntries = append(m.sessionPickerEntries, session.Entry{
		ID: "session-realfts", Preview: "nothing matching here", UpdatedAt: time.Now(),
	})
	m.sessionPickerInput = "deepbodyterm"
	m.applySessionPickerFilter()
	if got := pickerEntryIDs(m.sessionPickerFiltered); len(got) != 1 || got[0] != "session-realfts" {
		t.Fatalf("filtered = %v, want [session-realfts] via real FTS index", got)
	}
}

// The 17-byte CWD tail cut must not tear a multi-byte rune straddling
// the window start.
func TestFormatSessionEntryAstralCWDStaysValidUTF8(t *testing.T) {
	// 28 bytes total; the 17-byte tail window starts at byte 11, inside
	// the astral rune at bytes 10-13.
	cwd := strings.Repeat("a", 10) + "\U0001F680" + strings.Repeat("b", 14)
	out := formatSessionEntry(session.Entry{ID: "sid", Preview: "hi", CWD: cwd}, "", 80)
	if !utf8.ValidString(out) {
		t.Fatalf("entry line is not valid UTF-8: %q", out)
	}
	if !strings.Contains(out, "...") {
		t.Fatalf("expected elided cwd in entry line: %q", out)
	}
}
