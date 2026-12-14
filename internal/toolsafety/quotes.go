package toolsafety

import (
	"regexp"
	"strings"
)

// MessageQuoteRange locates one non-blank Markdown blockquote span in normalized
// LF coordinates (Start inclusive, End exclusive).
type MessageQuoteRange struct {
	Start int
	End   int
}

var (
	blockquoteSpanRe   = regexp.MustCompile(`(?m)^ {0,3}>[^\n]*(?:\n {0,3}>[^\n]*)*`)
	blockquotePrefixRe = regexp.MustCompile(`(?m)^ {0,3}>[ \t]?`)
)

// ExtractQuoteText strips one Markdown blockquote marker (`> `) from each line
// of a normalized quote block and converts CRLF/CR line endings to LF.
func ExtractQuoteText(block string) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(block, "\r\n", "\n"), "\r", "\n")
	return blockquotePrefixRe.ReplaceAllString(norm, "")
}

// MessageQuoteRanges returns ordered non-blank blockquote spans within text.
// Inline `>` expressions (e.g. `if a > b`) are ignored; blank `>` blocks are skipped.
func MessageQuoteRanges(text string) []MessageQuoteRange {
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	matches := blockquoteSpanRe.FindAllStringIndex(norm, -1)
	if len(matches) == 0 {
		return nil
	}
	ranges := make([]MessageQuoteRange, 0, len(matches))
	for _, m := range matches {
		if strings.TrimSpace(ExtractQuoteText(norm[m[0]:m[1]])) == "" {
			continue
		}
		ranges = append(ranges, MessageQuoteRange{Start: m[0], End: m[1]})
	}
	return ranges
}

// ExtractMessageQuotes returns the cleaned inner text for every blockquote span.
func ExtractMessageQuotes(text string) []string {
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	spans := MessageQuoteRanges(norm)
	if len(spans) == 0 {
		return nil
	}
	out := make([]string, len(spans))
	for i, sp := range spans {
		out[i] = ExtractQuoteText(norm[sp.Start:sp.End])
	}
	return out
}

// FormatQuoteReply wraps excerpt as a Markdown blockquote followed by reply.
func FormatQuoteReply(excerpt, reply string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(excerpt, "\r\n", "\n"), "\r", "\n"))
	if cleaned == "" {
		return reply
	}
	lines := strings.Split(cleaned, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	block := strings.Join(lines, "\n")
	if strings.TrimSpace(reply) == "" {
		return block
	}
	return block + "\n\n" + reply
}
