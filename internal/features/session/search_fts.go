package session

import (
	"context"
	"strings"
	"time"

	store "github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/sessionquery"
)

// sessionQueryService resolves the FTS5 session-search service. It is a var
// so tests can substitute a temp-dir service (the process-wide
// DefaultService is a sync.Once singleton keyed to the real state dir).
var sessionQueryService = sessionquery.DefaultService

const (
	// sessionSearchTimeout bounds one unified search. The first FTS page
	// syncs the index (bounded internally to 3s of sync work); the linear
	// fallback below is the historical behaviour and is unbounded by
	// design, exactly as before this unification.
	sessionSearchTimeout = 15 * time.Second
	// ftsPageSize is the sessionquery per-query limit cap (50).
	ftsPageSize = 50
	// ftsMaxBytes lifts the sessionquery 16 KiB default byte bound: CLI
	// callers render only a snippet/preview per match, and the linear
	// fallback had no byte bound either.
	ftsMaxBytes = 64 << 20
)

// SearchSessions searches saved sessions for query. It prefers the FTS5
// index (internal/sessionquery): ranked, stemmed, and covering message
// content, text parts, tool names, and tool results. Whenever FTS is
// unavailable — service construction fails, the search errors, or the index
// returns no matches (e.g. a mid-token substring the prefix tokenizer
// cannot match) — it falls back to the historical linear substring scan
// (store.SearchSessions), so behaviour is identical when FTS is
// unavailable.
func SearchSessions(query string, maxResults int) ([]store.SearchResult, error) {
	if results, ok := searchSessionsFTS(query, maxResults); ok {
		return results, nil
	}
	return store.SearchSessions(query, maxResults)
}

func searchSessionsFTS(query string, maxResults int) ([]store.SearchResult, bool) {
	if maxResults <= 0 || strings.TrimSpace(query) == "" {
		return nil, false
	}
	svc, err := sessionQueryService()
	if err != nil || svc == nil {
		return nil, false
	}

	ctx, cancel := context.WithTimeout(context.Background(), sessionSearchTimeout)
	defer cancel()

	var out []store.SearchResult
	offset := 0
	for len(out) < maxResults {
		page := min(ftsPageSize, maxResults-len(out))
		params := sessionquery.SearchParams{
			Query:    query,
			Limit:    page,
			Offset:   offset,
			MaxBytes: ftsMaxBytes,
		}
		var resp *sessionquery.SearchResponse
		if offset == 0 {
			// First page syncs the index (Service.Search); later pages
			// read the just-synced index directly to avoid re-syncing
			// per page.
			resp, err = svc.Search(ctx, params)
		} else {
			resp, err = svc.DB().Search(ctx, params)
		}
		if err != nil || resp == nil {
			if len(out) > 0 {
				return out, true
			}
			return nil, false
		}
		for _, m := range resp.Matches {
			preview := m.Snippet
			if preview == "" {
				preview = m.Content
			}
			out = append(out, store.SearchResult{
				SessionID: m.SessionID,
				MsgIndex:  m.MsgIndex,
				Role:      m.Role,
				Preview:   preview,
			})
		}
		if len(resp.Matches) == 0 || !resp.HasMore {
			break
		}
		offset += len(resp.Matches)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}
