package lsp

import (
	"encoding/json"
	"strings"
	"testing"
)

// Astral-plane fixture: "𝄞a𐍈b"
//
//	𝄞 = U+1D11E (2 UTF-16 units, 4 UTF-8 bytes, 1 rune)
//	a = 1 unit / 1 byte / 1 rune
//	𐍈 = U+10348 (2 UTF-16 units, 4 UTF-8 bytes, 1 rune)
//	b = 1 unit / 1 byte / 1 rune
//
// Total: 6 UTF-16 units, 10 UTF-8 bytes, 4 runes.
const astralLine = "𝄞a𐍈b"

func TestColumnToByteOffsetUTF16Astral(t *testing.T) {
	cases := []struct {
		column int
		want   int
	}{
		{0, 0},  // at 𝄞
		{1, 4},  // mid-surrogate: snaps forward past 𝄞 (rename-path behavior)
		{2, 4},  // at a
		{3, 5},  // at 𐍈
		{4, 9},  // mid-surrogate: snaps forward past 𐍈
		{5, 9},  // at b
		{6, 10}, // end of line
	}
	for _, tc := range cases {
		got, err := ColumnToByteOffset(astralLine, tc.column, PositionEncodingUTF16)
		if err != nil {
			t.Fatalf("column %d: %v", tc.column, err)
		}
		if got != tc.want {
			t.Errorf("column %d: byte offset %d, want %d", tc.column, got, tc.want)
		}
	}
	if got := UTF16Length(astralLine); got != 6 {
		t.Errorf("UTF16Length = %d, want 6", got)
	}
	for _, bad := range []int{-1, 7, 99} {
		if _, err := ColumnToByteOffset(astralLine, bad, PositionEncodingUTF16); err == nil {
			t.Errorf("column %d must be rejected", bad)
		}
	}
}

func TestColumnToByteOffsetUTF8Astral(t *testing.T) {
	cases := []struct {
		column int
		want   int
	}{
		{0, 0}, {4, 4}, {5, 5}, {9, 9}, {10, 10},
	}
	for _, tc := range cases {
		got, err := ColumnToByteOffset(astralLine, tc.column, PositionEncodingUTF8)
		if err != nil {
			t.Fatalf("column %d: %v", tc.column, err)
		}
		if got != tc.want {
			t.Errorf("column %d: byte offset %d, want %d", tc.column, got, tc.want)
		}
	}
	// Columns inside a multi-byte rune are rejected, not mis-spliced.
	for _, bad := range []int{1, 2, 3, 6, 7, 8, -1, 11} {
		if _, err := ColumnToByteOffset(astralLine, bad, PositionEncodingUTF8); err == nil {
			t.Errorf("column %d must be rejected", bad)
		}
	}
}

func TestColumnToByteOffsetUTF32Astral(t *testing.T) {
	cases := []struct {
		column int
		want   int
	}{
		{0, 0}, {1, 4}, {2, 5}, {3, 9}, {4, 10},
	}
	for _, tc := range cases {
		got, err := ColumnToByteOffset(astralLine, tc.column, PositionEncodingUTF32)
		if err != nil {
			t.Fatalf("column %d: %v", tc.column, err)
		}
		if got != tc.want {
			t.Errorf("column %d: byte offset %d, want %d", tc.column, got, tc.want)
		}
	}
	if _, err := ColumnToByteOffset(astralLine, 5, PositionEncodingUTF32); err == nil {
		t.Error("column beyond rune count must be rejected")
	}
}

func TestColumnToByteOffsetEmptyEncodingDefaultsUTF16(t *testing.T) {
	got, err := ColumnToByteOffset(astralLine, 2, "")
	if err != nil || got != 4 {
		t.Fatalf("empty encoding must behave as UTF-16, got %d, %v", got, err)
	}
}

func TestApplyTextEditsUTF16Astral(t *testing.T) {
	// Whole-line range: UTF-16 length is 4, rune count is 3. The old
	// rune-index code rejected character 4 as out of range.
	content := "𝄞 x\n"
	out, err := ApplyTextEdits(content, []TextEdit{{
		Range:   Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 4}},
		NewText: "y",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if out != "y\n" {
		t.Errorf("whole-line edit: got %q, want %q", out, "y\n")
	}

	// Mid-line replace after an astral character: "alpha" starts at
	// UTF-16 column 2 (after 𝄞), rune column 1.
	out, err = ApplyTextEdits("𝄞alpha\n", []TextEdit{{
		Range:   Range{Start: Position{Line: 0, Character: 2}, End: Position{Line: 0, Character: 7}},
		NewText: "beta",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if out != "𝄞beta\n" {
		t.Errorf("mid-line edit: got %q, want %q", out, "𝄞beta\n")
	}

	// Same shape as the rename-path fixture.
	out, err = ApplyTextEdits("x := \"𝄞\"; alpha = 1\n", []TextEdit{{
		Range:   Range{Start: Position{Line: 0, Character: 11}, End: Position{Line: 0, Character: 16}},
		NewText: "beta",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if out != "x := \"𝄞\"; beta = 1\n" {
		t.Errorf("rename-fixture edit: got %q", out)
	}
}

func TestApplyTextEditsUTF16AstralOutOfRangeRejected(t *testing.T) {
	// "𝄞\n" is 2 UTF-16 units; column 3 is beyond the line.
	_, err := ApplyTextEdits("𝄞\n", []TextEdit{{
		Range:   Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 3}},
		NewText: "x",
	}})
	if err == nil {
		t.Fatal("expected out-of-range rejection past UTF-16 line length")
	}
	if !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("error should mention out of range, got %v", err)
	}
}

func TestApplyTextEditsWithEncodingUTF8AndUTF32(t *testing.T) {
	// UTF-8: "alpha" after 𝄞 starts at byte 4, ends at byte 9.
	out, err := ApplyTextEditsWithEncoding("𝄞alpha\n", []TextEdit{{
		Range:   Range{Start: Position{Line: 0, Character: 4}, End: Position{Line: 0, Character: 9}},
		NewText: "beta",
	}}, PositionEncodingUTF8)
	if err != nil {
		t.Fatal(err)
	}
	if out != "𝄞beta\n" {
		t.Errorf("utf-8 edit: got %q", out)
	}

	// UTF-32: "alpha" after 𝄞 starts at rune 1, ends at rune 6.
	out, err = ApplyTextEditsWithEncoding("𝄞alpha\n", []TextEdit{{
		Range:   Range{Start: Position{Line: 0, Character: 1}, End: Position{Line: 0, Character: 6}},
		NewText: "beta",
	}}, PositionEncodingUTF32)
	if err != nil {
		t.Fatal(err)
	}
	if out != "𝄞beta\n" {
		t.Errorf("utf-32 edit: got %q", out)
	}
}

func TestNegotiatePositionEncoding(t *testing.T) {
	cases := []struct {
		declared string
		want     PositionEncoding
	}{
		{"", PositionEncodingUTF16},         // server ignored the capability: spec default
		{"utf-16", PositionEncodingUTF16},   // offered and declared
		{"UTF-16", PositionEncodingUTF16},   // case-insensitive
		{" utf-16 ", PositionEncodingUTF16}, // whitespace-tolerant
		{"utf-8", PositionEncodingUTF8},     // offered (second) and declared
		{"UTF-8", PositionEncodingUTF8},     // case-insensitive
		{" utf-8 ", PositionEncodingUTF8},   // whitespace-tolerant
		{"utf-32", PositionEncodingUTF16},   // not offered: fall back to spec default
		{"bogus", PositionEncodingUTF16},    // unknown: fall back
		{"utf-16 ", PositionEncodingUTF16},  // trailing space
	}
	for _, tc := range cases {
		if got := NegotiatePositionEncoding(tc.declared); got != tc.want {
			t.Errorf("NegotiatePositionEncoding(%q) = %q, want %q", tc.declared, got, tc.want)
		}
	}
	if got := NormalizePositionEncoding(""); got != PositionEncodingUTF16 {
		t.Errorf("NormalizePositionEncoding(\"\") = %q, want utf-16", got)
	}
	if got := NormalizePositionEncoding(PositionEncodingUTF8); got != PositionEncodingUTF8 {
		t.Errorf("NormalizePositionEncoding(utf-8) = %q, want utf-8", got)
	}
}

func TestPositionEncodingFromInitializeResult(t *testing.T) {
	cases := []struct {
		name   string
		result string
		want   PositionEncoding
	}{
		{"declared utf-16", `{"capabilities":{"positionEncoding":"utf-16"}}`, PositionEncodingUTF16},
		{"no capabilities", `{}`, PositionEncodingUTF16},
		{"null capabilities", `{"capabilities":null}`, PositionEncodingUTF16},
		{"null result", `null`, PositionEncodingUTF16},
		{"empty result", ``, PositionEncodingUTF16},
		{"declared utf-8", `{"capabilities":{"positionEncoding":"utf-8"}}`, PositionEncodingUTF8},
		{"declared utf-32 not offered", `{"capabilities":{"positionEncoding":"utf-32"}}`, PositionEncodingUTF16},
		{"garbage", `{not json`, PositionEncodingUTF16},
		{"other fields ignored", `{"serverInfo":{"name":"x"},"capabilities":{"positionEncoding":"utf-16","textDocumentSync":1}}`, PositionEncodingUTF16},
	}
	for _, tc := range cases {
		if got := positionEncodingFromInitializeResult(json.RawMessage(tc.result)); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestInitializeParamsOfferUTF16ThenUTF8(t *testing.T) {
	raw, err := json.Marshal(initializeParams())
	if err != nil {
		t.Fatal(err)
	}
	var params struct {
		Capabilities struct {
			General struct {
				PositionEncodings []string `json:"positionEncodings"`
			} `json:"general"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	got := params.Capabilities.General.PositionEncodings
	if len(got) != 2 || got[0] != "utf-16" || got[1] != "utf-8" {
		t.Fatalf("initialize must offer exactly [\"utf-16\", \"utf-8\"] (UTF-16 preferred), got %v (params: %s)", got, raw)
	}
	// Offered list and negotiate must agree.
	if enc := OfferedPositionEncodings(); len(enc) != 2 || enc[0] != PositionEncodingUTF16 || enc[1] != PositionEncodingUTF8 {
		t.Fatalf("OfferedPositionEncodings = %v, want [utf-16 utf-8]", enc)
	}
}

func TestEncodedLength(t *testing.T) {
	// astralLine: 10 UTF-8 bytes, 6 UTF-16 units, 4 runes.
	if got := EncodedLength(astralLine, PositionEncodingUTF8); got != 10 {
		t.Errorf("utf-8 EncodedLength = %d, want 10 (byte length)", got)
	}
	if got := EncodedLength(astralLine, PositionEncodingUTF16); got != 6 {
		t.Errorf("utf-16 EncodedLength = %d, want 6", got)
	}
	if got := EncodedLength(astralLine, PositionEncodingUTF32); got != 4 {
		t.Errorf("utf-32 EncodedLength = %d, want 4 (rune count)", got)
	}
	if got := EncodedLength(astralLine, ""); got != 6 {
		t.Errorf("empty encoding EncodedLength = %d, want 6 (spec-default UTF-16)", got)
	}
	// EncodedLength is the column of the end-of-string byte offset:
	// ColumnToByteOffset must round-trip it back to len(s).
	for _, enc := range []PositionEncoding{PositionEncodingUTF8, PositionEncodingUTF16, PositionEncodingUTF32} {
		col := EncodedLength(astralLine, enc)
		off, err := ColumnToByteOffset(astralLine, col, enc)
		if err != nil || off != len(astralLine) {
			t.Errorf("%s: column %d round-trips to byte %d (%v), want %d", enc, col, off, err, len(astralLine))
		}
	}
}

func TestLSPClientPositionEncodingDefault(t *testing.T) {
	var nilClient *LSPClient
	if got := nilClient.PositionEncoding(); got != PositionEncodingUTF16 {
		t.Errorf("nil client encoding = %q, want utf-16", got)
	}
	if got := (&LSPClient{}).PositionEncoding(); got != PositionEncodingUTF16 {
		t.Errorf("zero client encoding = %q, want utf-16", got)
	}
	c := &LSPClient{positionEncoding: PositionEncodingUTF8}
	if got := c.PositionEncoding(); got != PositionEncodingUTF8 {
		t.Errorf("explicit utf-8 client encoding = %q, want utf-8", got)
	}
}
