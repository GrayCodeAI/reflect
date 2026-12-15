package toolsafety

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// RetentionStrategy selects which ends of a text stream TextRetainer keeps.
type RetentionStrategy string

const (
	RetainHead     RetentionStrategy = "head"
	RetainTail     RetentionStrategy = "tail"
	RetainHeadTail RetentionStrategy = "headTail"
)

// RetainedText holds the bounded UTF-8 result and exact omitted byte count.
type RetainedText struct {
	Text         string
	Truncated    bool
	OmittedBytes int
}

// TextRetainer bounds a byte-oriented text stream using head, tail, or headTail
// budgets without allocating unbounded memory or splitting UTF-8 code points at cuts.
// Ported from DeepSeek-Harness @deepseek-ai/dsh-output-retention.
type TextRetainer struct {
	prefixCap  int
	suffixCap  int
	prefix     []byte
	suffix     []byte
	totalBytes int
}

// NewTextRetainer constructs a validated TextRetainer for the chosen strategy.
func NewTextRetainer(strategy RetentionStrategy, headBytes, tailBytes int) (*TextRetainer, error) {
	if headBytes < 0 || tailBytes < 0 {
		return nil, fmt.Errorf("output-retention: negative byte budget (%d, %d)", headBytes, tailBytes)
	}
	r := &TextRetainer{}
	switch strategy {
	case RetainHead:
		r.prefixCap = headBytes
	case RetainTail:
		r.suffixCap = tailBytes
	case RetainHeadTail:
		r.prefixCap = headBytes
		r.suffixCap = tailBytes
	default:
		return nil, fmt.Errorf("output-retention: unknown retention strategy %q", strategy)
	}
	return r, nil
}

// Push feeds one byte chunk into the bounded prefix/suffix accumulators.
func (r *TextRetainer) Push(chunk []byte) {
	if r == nil || len(chunk) == 0 {
		return
	}
	r.totalBytes += len(chunk)

	if len(r.prefix) < r.prefixCap {
		take := min(r.prefixCap-len(r.prefix), len(chunk))
		r.prefix = append(r.prefix, chunk[:take]...)
	}

	if r.suffixCap > 0 {
		r.suffix = append(r.suffix, chunk...)
		if len(r.suffix) > r.suffixCap {
			r.suffix = append([]byte(nil), r.suffix[len(r.suffix)-r.suffixCap:]...)
		}
	}
}

// PushString feeds a string chunk into the retainer.
func (r *TextRetainer) PushString(s string) {
	if r == nil || s == "" {
		return
	}
	r.Push([]byte(s))
}

func (r *TextRetainer) FinishWithSeparator(sep string) RetainedText {
	if r == nil || r.totalBytes == 0 {
		return RetainedText{}
	}
	prefixLen := min(r.totalBytes, r.prefixCap)
	suffixLen := min(r.totalBytes-prefixLen, r.suffixCap)

	head := r.prefix[:prefixLen]
	var tail []byte
	if suffixLen > 0 && len(r.suffix) >= suffixLen {
		tail = r.suffix[len(r.suffix)-suffixLen:]
	}

	budgetOmitted := r.totalBytes - prefixLen - suffixLen
	if budgetOmitted <= 0 {
		// Nothing was omitted by budget: decode joined slice as one contiguous
		// string so a multi-byte rune straddling prefixCap|suffixCap is intact.
		combined := make([]byte, 0, len(head)+len(tail))
		combined = append(combined, head...)
		combined = append(combined, tail...)
		return RetainedText{Text: string(combined)}
	}

	keptHead := trimTrailingPartialUTF8(head)
	keptTail := trimLeadingContinuationUTF8(tail)
	omitted := r.totalBytes - len(keptHead) - len(keptTail)

	var text string
	switch {
	case len(keptHead) > 0 && len(keptTail) > 0:
		text = string(keptHead) + sep + string(keptTail)
	case len(keptHead) > 0:
		text = string(keptHead)
	default:
		text = string(keptTail)
	}
	return RetainedText{
		Text:         text,
		Truncated:    omitted > 0,
		OmittedBytes: omitted,
	}
}

// Finish emits retained text using HeadTailMarker when both ends are kept.
func (r *TextRetainer) Finish() RetainedText {
	return r.FinishWithSeparator(HeadTailMarker)
}

func trimTrailingPartialUTF8(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	i := len(b) - 1
	// Walk backward across at most 3 UTF-8 continuation bytes (10xxxxxx) to
	// find the lead byte of the trailing sequence.
	for i >= 0 && (b[i]&0xc0) == 0x80 && len(b)-i <= 3 {
		i--
	}
	if i < 0 {
		return b
	}
	lead := b[i]
	var expected int
	switch {
	case lead < 0x80:
		expected = 1
	case lead&0xe0 == 0xc0:
		expected = 2
	case lead&0xf0 == 0xe0:
		expected = 3
	case lead&0xf8 == 0xf0:
		expected = 4
	default:
		return b
	}
	if len(b)-i < expected {
		return b[:i]
	}
	return b
}

func trimLeadingContinuationUTF8(b []byte) []byte {
	i := 0
	for i < len(b) && !utf8.RuneStart(b[i]) {
		i++
	}
	return b[i:]
}

// RetainedItems is the bounded output of ItemRetainer.
type RetainedItems[T any] struct {
	Items     []T
	Truncated bool
	Seen      int
	Kept      int
	Omitted   int
}

// ItemRetainer keeps the first maxItems logical units while tracking exact seen
// and omitted counts. Ported from DSH @deepseek-ai/dsh-output-retention.
type ItemRetainer[T any] struct {
	maxItems int
	items    []T
	seen     int
	omitted  int
}

// NewItemRetainer creates an ItemRetainer with the given item budget.
func NewItemRetainer[T any](maxItems int) (*ItemRetainer[T], error) {
	if maxItems < 0 {
		return nil, fmt.Errorf("output-retention: maxItems (%d) must be >= 0", maxItems)
	}
	return &ItemRetainer[T]{maxItems: maxItems}, nil
}

// Push records one item and reports whether it was retained.
func (r *ItemRetainer[T]) Push(item T) (kept bool) {
	r.seen++
	if len(r.items) < r.maxItems {
		r.items = append(r.items, item)
		return true
	}
	r.omitted++
	return false
}

// Finish returns the retained snapshot and exact counts.
func (r *ItemRetainer[T]) Finish() RetainedItems[T] {
	return RetainedItems[T]{
		Items:     r.items,
		Truncated: r.omitted > 0,
		Seen:      r.seen,
		Kept:      len(r.items),
		Omitted:   r.omitted,
	}
}

// DescribeOmitted produces neutral omission wording matching DSH output-retention.
func DescribeOmitted(omitted int, unit string) string {
	if omitted <= 0 {
		return ""
	}
	return fmt.Sprintf("Omitted %d %s.", omitted, unit)
}

// FormatSpillNotice builds a recoverable spill-policy footer carrying exact
// omitted byte/image counts plus locator and retrieval hint.
func FormatSpillNotice(omittedBytes int, locator, retrievalHint string, omittedImages int) string {
	var parts []string
	if clause := DescribeOmitted(omittedBytes, "bytes"); clause != "" {
		parts = append(parts, clause)
	}
	if omittedImages > 0 {
		parts = append(parts, fmt.Sprintf("Omitted %d images.", omittedImages))
	}
	if locator != "" {
		parts = append(parts, "Full formatted result stored at: "+locator)
	}
	if retrievalHint != "" {
		parts = append(parts, retrievalHint)
	}
	return "(" + strings.Join(parts, " ") + ")"
}
