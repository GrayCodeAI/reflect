package config

import "unicode/utf8"

// truncateToUTF8Boundary returns s cut to at most n bytes, snapped
// back to a UTF-8 rune boundary: when the cut at n would split a
// multi-byte rune, the partial rune is trimmed entirely instead of
// emitting its leading bytes. The result never exceeds n bytes (the
// budget is never expanded); for valid UTF-8 the snap backs off at
// most 3 bytes. Cuts at exactly a rune boundary — and any cut of
// pure ASCII — are unchanged. Callers that report byte counts must
// use len of the returned string so accounting matches the bytes
// actually emitted.
func truncateToUTF8Boundary(s string, n int) string {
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
