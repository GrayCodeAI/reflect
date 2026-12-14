package toolsafety

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTextRetainer_HeadTailUTF8Boundaries(t *testing.T) {
	r, err := NewTextRetainer(RetainHeadTail, 5, 5)
	if err != nil {
		t.Fatal(err)
	}
	// Multi-byte UTF-8 runes ('🚀' = 4 bytes) straddling cut boundaries.
	payload := "abcd🚀🚀🚀wxyz"
	r.PushString(payload[:7])
	r.PushString(payload[7:])

	res := r.Finish()
	if !res.Truncated || res.OmittedBytes <= 0 {
		t.Fatalf("expected truncated result with omitted bytes, got %+v", res)
	}
	if !utf8.ValidString(res.Text) || strings.ContainsRune(res.Text, utf8.RuneError) {
		t.Fatalf("cut emitted invalid UTF-8 / replacement rune: %q", res.Text)
	}
	if !strings.HasPrefix(res.Text, "abcd") || !strings.HasSuffix(res.Text, "wxyz") {
		t.Fatalf("headTail lost head or tail ends: %q", res.Text)
	}
	expectedOmitted := len(payload) - len("abcd") - len("wxyz")
	if res.OmittedBytes != expectedOmitted {
		t.Fatalf("OmittedBytes = %d, want %d", res.OmittedBytes, expectedOmitted)
	}
}

func TestTextRetainer_AdjacentPrefixSuffixNoCorruption(t *testing.T) {
	r, err := NewTextRetainer(RetainHeadTail, 6, 4)
	if err != nil {
		t.Fatal(err)
	}
	// Total 10 bytes: 'abcd' (4) + '🚀' (4, straddles 6|4 boundary!) + 'yz' (2)
	s := "abcd🚀yz"
	r.PushString(s)
	res := r.Finish()
	if res.Truncated || res.OmittedBytes != 0 || res.Text != s {
		t.Fatalf("expected uncorrupted contiguous output %q, got %+v", s, res)
	}
}

func TestItemRetainer_ExactCounts(t *testing.T) {
	r, err := NewItemRetainer[string](2)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Push("a") || !r.Push("b") || r.Push("c") {
		t.Fatal("unexpected Push decisions")
	}
	out := r.Finish()
	if !out.Truncated || out.Seen != 3 || out.Kept != 2 || out.Omitted != 1 {
		t.Fatalf("unexpected ItemRetainer summary: %+v", out)
	}
}
