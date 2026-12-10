package toolsafety

import "unicode/utf8"

// TruncateToUTF8Boundary returns s cut to at most n bytes, snapped back
// to a UTF-8 rune boundary: when the cut at n would split a multi-byte
// rune, the partial rune is trimmed entirely instead of emitting its
// leading bytes. The result never exceeds n bytes (the budget is never
// expanded); for valid UTF-8 the snap backs off at most 3 bytes. Cuts at
// exactly a rune boundary — and any cut of pure ASCII — are unchanged.
// Callers that also need the dropped remainder should partition at
// len(returned): dropped := s[len(kept):], so byte counts and notices
// reflect the post-snap lengths actually emitted. This is the one shared
// implementation behind config's truncateToUTF8Boundary delegate and the
// tool/engine output cuts (see docs/plans/top20-improve7-batch-c.md for
// the layering rationale: toolsafety is imported by config, engine, and
// tool, and imports none of them).
func TruncateToUTF8Boundary(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if n >= len(s) {
		return s
	}
	// s[n] is the first excluded byte. If it is a continuation byte,
	// the cut landed inside a rune; walk back to that rune's start.
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// TruncateTailToUTF8Boundary returns the last at most n bytes of s,
// snapped forward to the start of the first complete rune inside the
// kept window: when the window starts mid-rune, the partial rune's
// leading bytes are dropped so the result begins at a rune boundary.
// The result is at most n bytes; for valid UTF-8 the snap skips at most
// 3 bytes. When n covers the whole string it is returned unchanged.
func TruncateTailToUTF8Boundary(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if n >= len(s) {
		return s
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// HeadTailMarker separates the kept head and tail in TruncateHeadTail.
const HeadTailMarker = "\n... (truncated) ...\n"

// TruncateHeadTail shortens s to at most maxLen bytes of content (plus the
// marker), keeping the first and last halves so both ends of s stay visible
// — the shape review prompts want. Both cuts snap to UTF-8 rune boundaries
// (worst case ≤3 fewer content bytes), so the result is valid UTF-8 whenever
// s is. Content of length ≤ maxLen is returned unchanged; the marker is
// emitted only when truncation actually happens. ASCII output is
// byte-identical to the historical hand-rolled head+tail splices this
// replaces (engine's truncateForReview and engine/review's
// truncateForPrompt were verbatim duplicates of this logic).
func TruncateHeadTail(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	half := maxLen / 2
	return TruncateToUTF8Boundary(s, half) + HeadTailMarker + TruncateTailToUTF8Boundary(s, half)
}
