package mention

import (
	"strings"
)

// Typed @-mentions (P1-8): @file, @symbol, @diff, @url. The legacy bare
// @path and @"quoted path" forms parse as KindFile for compatibility
// with ParseMentions callers.

type MentionKind string

const (
	KindFile   MentionKind = "file"
	KindSymbol MentionKind = "symbol"
	KindDiff   MentionKind = "diff"
	KindURL    MentionKind = "url"
)

// TypedMention is one @-token in the input. Start/End are byte offsets
// of the whole token (including any quotes) in the source string.
type TypedMention struct {
	Kind  MentionKind
	Value string // file path, symbol name, diff base (may be ""), or URL
	Raw   string // token text as typed, without "@" (quotes stripped)
	Start int
	End   int
}

// ParseTypedMentions extracts typed @-mentions from input. A token is
// recognized at the start of the input or after whitespace/punctuation
// that cannot be part of an identifier (so email-like "a@b" is skipped).
func ParseTypedMentions(input string) []TypedMention {
	var out []TypedMention
	i := 0
	for i < len(input) {
		at := strings.IndexByte(input[i:], '@')
		if at < 0 {
			break
		}
		at += i
		if at > 0 && !isMentionBoundary(input[at-1]) {
			i = at + 1
			continue
		}
		m, next, ok := scanMention(input, at)
		if !ok {
			i = at + 1
			continue
		}
		out = append(out, m)
		i = next
	}
	return out
}

func isMentionBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '(', '[', '{', '"', '\'', ':', ';', ',':
		return true
	}
	return false
}

func scanMention(input string, at int) (TypedMention, int, bool) {
	rest := input[at+1:]
	if rest == "" {
		return TypedMention{}, at + 1, false
	}
	// Quoted form: @"..." — content classified like an unquoted token.
	if rest[0] == '"' {
		end := strings.IndexByte(rest[1:], '"')
		if end < 0 {
			return TypedMention{}, at + 1, false
		}
		content := rest[1 : 1+end]
		tokenEnd := at + 1 + end + 2
		m := classifyToken(content)
		m.Raw = content
		m.Start = at
		m.End = tokenEnd
		return m, tokenEnd, true
	}
	// Unquoted: token runs to whitespace.
	end := len(rest)
	for j := 0; j < len(rest); j++ {
		if rest[j] == ' ' || rest[j] == '\t' || rest[j] == '\n' || rest[j] == '\r' {
			end = j
			break
		}
	}
	token := strings.TrimRight(rest[:end], ",;:!?)]}.")
	if token == "" {
		return TypedMention{}, at + 1, false
	}
	tokenEnd := at + 1 + len(token)
	m := classifyToken(token)
	m.Raw = token
	m.Start = at
	m.End = tokenEnd
	return m, tokenEnd, true
}

// classifyToken maps a token body (after @) to a kind and value.
func classifyToken(token string) TypedMention {
	switch {
	case strings.HasPrefix(token, "http://") || strings.HasPrefix(token, "https://"):
		return TypedMention{Kind: KindURL, Value: token}
	case strings.HasPrefix(token, "url:"):
		return TypedMention{Kind: KindURL, Value: strings.TrimPrefix(token, "url:")}
	case token == "diff":
		return TypedMention{Kind: KindDiff, Value: ""}
	case strings.HasPrefix(token, "diff:"):
		return TypedMention{Kind: KindDiff, Value: strings.TrimPrefix(token, "diff:")}
	case strings.HasPrefix(token, "symbol:"):
		return TypedMention{Kind: KindSymbol, Value: strings.TrimPrefix(token, "symbol:")}
	case strings.HasPrefix(token, "file:"):
		return TypedMention{Kind: KindFile, Value: strings.TrimPrefix(token, "file:")}
	default:
		return TypedMention{Kind: KindFile, Value: token}
	}
}

// RemoveMentions returns input with the given mention tokens removed.
func RemoveMentions(input string, mentions []TypedMention) string {
	if len(mentions) == 0 {
		return input
	}
	var b strings.Builder
	last := 0
	for _, m := range mentions {
		if m.Start < last || m.End > len(input) {
			continue
		}
		b.WriteString(input[last:m.Start])
		last = m.End
	}
	b.WriteString(input[last:])
	return strings.TrimSpace(b.String())
}
