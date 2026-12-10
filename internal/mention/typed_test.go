package mention

import (
	"strings"
	"testing"
)

func kindsOf(ms []TypedMention) []MentionKind {
	out := make([]MentionKind, len(ms))
	for i, m := range ms {
		out[i] = m.Kind
	}
	return out
}

func TestParseTypedMentionsAllKinds(t *testing.T) {
	input := "look at @file:src/main.go:10-20 and @symbol:Connect plus @diff and @url:https://example.com/docs"
	ms := ParseTypedMentions(input)
	want := []MentionKind{KindFile, KindSymbol, KindDiff, KindURL}
	got := kindsOf(ms)
	if len(got) != len(want) {
		t.Fatalf("kinds = %v, want %v (mentions %+v)", got, want, ms)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("mention %d kind = %q, want %q", i, got[i], want[i])
		}
	}
	if ms[0].Value != "src/main.go:10-20" {
		t.Errorf("file value = %q", ms[0].Value)
	}
	if ms[1].Value != "Connect" {
		t.Errorf("symbol value = %q", ms[1].Value)
	}
	if ms[2].Value != "" {
		t.Errorf("diff value = %q, want empty (working tree)", ms[2].Value)
	}
	if ms[3].Value != "https://example.com/docs" {
		t.Errorf("url value = %q", ms[3].Value)
	}
	clean := RemoveMentions(input, ms)
	if got := strings.Fields(clean); len(got) != 5 || got[0] != "look" || got[4] != "and" {
		t.Errorf("clean = %q", clean)
	}
}

func TestParseTypedMentionsDiffBaseAndLegacy(t *testing.T) {
	ms := ParseTypedMentions("compare @diff:main with @src/old.go please")
	if len(ms) != 2 {
		t.Fatalf("mentions = %+v", ms)
	}
	if ms[0].Kind != KindDiff || ms[0].Value != "main" {
		t.Errorf("diff mention = %+v", ms[0])
	}
	if ms[1].Kind != KindFile || ms[1].Value != "src/old.go" {
		t.Errorf("legacy mention = %+v", ms[1])
	}
}

func TestParseTypedMentionsQuotedAndBoundary(t *testing.T) {
	ms := ParseTypedMentions(`check @"path with spaces/file.go" and mail me at user@example.com`)
	if len(ms) != 1 {
		t.Fatalf("mentions = %+v, want only the quoted file (email skipped)", ms)
	}
	if ms[0].Kind != KindFile || ms[0].Value != "path with spaces/file.go" {
		t.Errorf("quoted mention = %+v", ms[0])
	}
}

func TestParseTypedMentionsURLTrailingPunctuation(t *testing.T) {
	input := "see (@url:https://example.com/a)."
	ms := ParseTypedMentions(input)
	if len(ms) != 1 || ms[0].Value != "https://example.com/a" {
		t.Fatalf("mentions = %+v", ms)
	}
}
