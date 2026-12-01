package tool

import "testing"

func TestAdjustIndentForLeadingWhitespacePreservesNesting(t *testing.T) {
	original := "    if x {\n        y()\n    }"
	matched := "        if x {\n            y()\n        }"
	replacement := "    if x {\n        z()\n        w()\n    }"

	want := "        if x {\n            z()\n            w()\n        }"
	if got := adjustIndentForLeadingWhitespace(original, matched, replacement); got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
}

func TestAdjustIndentForLeadingWhitespaceBlankLines(t *testing.T) {
	original := "  a\n  b"
	matched := "    a\n    b"
	replacement := "  a\n\n  b"

	want := "    a\n\n    b"
	if got := adjustIndentForLeadingWhitespace(original, matched, replacement); got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
}

func TestAdjustIndentForLeadingWhitespaceDeletion(t *testing.T) {
	original := "    a"
	matched := "        a"
	if got := adjustIndentForLeadingWhitespace(original, matched, ""); got != "" {
		t.Fatalf("deletion produced %q, want empty", got)
	}
}

func TestAdjustIndentForLeadingWhitespaceDifferentContent(t *testing.T) {
	original := "    a"
	matched := "        b"
	replacement := "    c"
	if got := adjustIndentForLeadingWhitespace(original, matched, replacement); got != replacement {
		t.Fatalf("unexpected reindent: %q", got)
	}
}
