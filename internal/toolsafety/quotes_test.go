package toolsafety

import (
	"slices"
	"testing"
)

func TestMessageQuotes_RecognitionAndFormatting(t *testing.T) {
	input := "Intro a > b math check.\r\n\r\n> First quoted line\r\n> Second line\r\n\r\n>\r\n\r\nMy response.\n   > Indented quote"
	quotes := ExtractMessageQuotes(input)
	want := []string{
		"First quoted line\nSecond line",
		"Indented quote",
	}
	if !slices.Equal(quotes, want) {
		t.Fatalf("ExtractMessageQuotes = %#v, want %#v", quotes, want)
	}

	formatted := FormatQuoteReply("line 1\n\nline 2", "Please revise.")
	expected := "> line 1\n>\n> line 2\n\nPlease revise."
	if formatted != expected {
		t.Fatalf("FormatQuoteReply = %q, want %q", formatted, expected)
	}
}
