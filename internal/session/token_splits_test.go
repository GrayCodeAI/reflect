package session

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
)

// Token splits persist beside spent_usd in the session meta so
// `reflect eval export --session` can emit ATIF splits. Sessions
// without the keys (saved before the fields existed, or with zero
// splits) load with zeros — the combined-only legacy behavior.
func TestSaveLoadTokenSplitsRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	s := &Session{
		ID: "token-splits", Model: "m", Provider: "p", SpentUSD: 1.5,
		PromptTokens: 1000, CompletionTokens: 200,
		CacheReadTokens: 800, CacheWriteTokens: 100,
		Messages: []Message{{Role: "user", Content: "hi"}},
	}
	if err := Save(s); err != nil {
		t.Fatal(err)
	}

	// The splits live in the JSONL meta line beside spent_usd.
	f, err := os.Open(jsonlPathFor(s.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	first := bufio.NewScanner(f)
	if !first.Scan() {
		t.Fatalf("session file has no meta line: %v", first.Err())
	}
	var meta map[string]any
	if err := json.Unmarshal(first.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{
		"spent_usd": 1.5, "prompt_tokens": 1000, "completion_tokens": 200,
		"cache_read_tokens": 800, "cache_write_tokens": 100,
	} {
		if got, ok := meta[key].(float64); !ok || got != want {
			t.Fatalf("meta[%q] = %v (present=%v), want %v", key, meta[key], ok, want)
		}
	}

	got, err := Load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PromptTokens != 1000 || got.CompletionTokens != 200 ||
		got.CacheReadTokens != 800 || got.CacheWriteTokens != 100 {
		t.Fatalf("loaded splits = %d/%d/%d/%d, want 1000/200/800/100",
			got.PromptTokens, got.CompletionTokens, got.CacheReadTokens, got.CacheWriteTokens)
	}
	if got.SpentUSD != 1.5 {
		t.Fatalf("loaded SpentUSD = %v, want 1.5", got.SpentUSD)
	}
}

// The sqlite and generations backends persist the Session struct
// itself (JSON header/payload), so the additive fields ride along
// without meta-key handling. Pin that behavior.
func TestTokenSplitsAcrossBackends(t *testing.T) {
	for _, backend := range []string{"sqlite", generationMode} {
		t.Run(backend, func(t *testing.T) {
			t.Setenv("REFLECT_STATE_DIR", t.TempDir())
			t.Setenv("REFLECT_SESSION_BACKEND", backend)

			s := &Session{
				ID: "splits-" + backend, Model: "m", SpentUSD: 2.5,
				PromptTokens: 3000, CompletionTokens: 400,
				CacheReadTokens: 2500, CacheWriteTokens: 50,
				Messages: []Message{{Role: "user", Content: "hi"}},
			}
			if err := Save(s); err != nil {
				t.Fatal(err)
			}
			got, err := Load(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.PromptTokens != 3000 || got.CompletionTokens != 400 ||
				got.CacheReadTokens != 2500 || got.CacheWriteTokens != 50 || got.SpentUSD != 2.5 {
				t.Fatalf("%s backend splits = %d/%d/%d/%d spent=%v, want 3000/400/2500/50 spent=2.5",
					backend, got.PromptTokens, got.CompletionTokens, got.CacheReadTokens, got.CacheWriteTokens, got.SpentUSD)
			}
		})
	}
}

func TestLoadLegacySessionWithoutTokenSplits(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// A session saved with zero splits writes no split keys — exactly
	// the shape of a pre-existing session file.
	s := &Session{
		ID: "token-legacy", Model: "m", SpentUSD: 0.5,
		Messages: []Message{{Role: "user", Content: "hi"}},
	}
	if err := Save(s); err != nil {
		t.Fatal(err)
	}

	got, err := Load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PromptTokens != 0 || got.CompletionTokens != 0 ||
		got.CacheReadTokens != 0 || got.CacheWriteTokens != 0 {
		t.Fatalf("legacy splits = %d/%d/%d/%d, want all zero",
			got.PromptTokens, got.CompletionTokens, got.CacheReadTokens, got.CacheWriteTokens)
	}
	if got.SpentUSD != 0.5 {
		t.Fatalf("legacy SpentUSD = %v, want 0.5", got.SpentUSD)
	}
}
