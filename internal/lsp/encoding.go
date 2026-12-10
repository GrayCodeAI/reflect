package lsp

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// PositionEncoding is an LSP position encoding (the unit of
// Position.Character). Per the LSP specification the default is UTF-16
// when a server declares none.
type PositionEncoding string

const (
	PositionEncodingUTF16 PositionEncoding = "utf-16"
	PositionEncodingUTF8  PositionEncoding = "utf-8"
	PositionEncodingUTF32 PositionEncoding = "utf-32"
)

// OfferedPositionEncodings returns the encodings offered to servers in
// `initialize`, in preference order: UTF-16 first, then UTF-8.
//
// UTF-16 is preferred so dual-support servers stay on the encoding every
// existing consumer already followed, including the passthrough sites
// whose unit is the negotiated encoding by construction (tool-input
// columns forwarded to the server, and displayed server columns).
// UTF-8 is offered second so a server that cannot do UTF-16 negotiates
// UTF-8 instead of being silently forced onto the spec-default UTF-16;
// every splicing site (rename edits, prepare-rename ranges, formatting
// edits) converts through the negotiated encoding. A server that
// declares nothing, or declares an encoding that was not offered (e.g.
// UTF-32), negotiates the spec default, UTF-16. See
// docs/plans/top20-improve5-batch-c.md.
func OfferedPositionEncodings() []PositionEncoding {
	return []PositionEncoding{PositionEncodingUTF16, PositionEncodingUTF8}
}

// NormalizePositionEncoding maps an encoding name to a supported one.
// Empty and unknown values fall back to the spec default, UTF-16.
func NormalizePositionEncoding(enc PositionEncoding) PositionEncoding {
	switch PositionEncoding(strings.ToLower(strings.TrimSpace(string(enc)))) {
	case PositionEncodingUTF8:
		return PositionEncodingUTF8
	case PositionEncodingUTF32:
		return PositionEncodingUTF32
	default:
		return PositionEncodingUTF16
	}
}

// encodingUnitName names the unit counted by enc for error messages.
func (e PositionEncoding) unitName() string {
	switch NormalizePositionEncoding(e) {
	case PositionEncodingUTF8:
		return "UTF-8"
	case PositionEncodingUTF32:
		return "UTF-32"
	default:
		return "UTF-16"
	}
}

// NegotiatePositionEncoding picks the encoding to use with a server
// that declared declared ("" when the server declared none). A declared
// encoding is honored only if it was offered; absent, unknown, or
// non-offered declarations fall back to UTF-16.
func NegotiatePositionEncoding(declared string) PositionEncoding {
	want := NormalizePositionEncoding(PositionEncoding(declared))
	for _, offered := range OfferedPositionEncodings() {
		if want == offered {
			return want
		}
	}
	return PositionEncodingUTF16
}

// positionEncodingFromInitializeResult extracts
// capabilities.positionEncoding from an `initialize` result and
// negotiates it. A missing/unparseable result yields UTF-16.
func positionEncodingFromInitializeResult(result json.RawMessage) PositionEncoding {
	if len(result) == 0 || string(result) == "null" {
		return PositionEncodingUTF16
	}
	var parsed struct {
		Capabilities struct {
			PositionEncoding string `json:"positionEncoding"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(result, &parsed); err != nil {
		return PositionEncodingUTF16
	}
	return NegotiatePositionEncoding(parsed.Capabilities.PositionEncoding)
}

// ColumnToByteOffset maps a 0-based LSP character column in line to the
// byte offset of that column, under enc. Astral-plane runes count as
// two UTF-16 units, one UTF-32 unit, and their UTF-8 byte width under
// the respective encodings.
//
// A UTF-16 column landing between the halves of a surrogate pair (which
// servers must not emit) snaps forward to the next rune boundary,
// matching the long-standing rename-path conversion this replaces.
// A UTF-8 column landing inside a multi-byte rune is rejected rather
// than mis-spliced. Columns beyond the line are rejected.
func ColumnToByteOffset(line string, column int, enc PositionEncoding) (int, error) {
	if column < 0 {
		return 0, fmt.Errorf("negative column %d", column)
	}
	switch NormalizePositionEncoding(enc) {
	case PositionEncodingUTF8:
		if column > len(line) {
			return 0, fmt.Errorf("column %d beyond end of line (line is %d UTF-8 units)", column+1, len(line))
		}
		if column == len(line) || utf8.RuneStart(line[column]) {
			return column, nil
		}
		return 0, fmt.Errorf("column %d splits a rune (not a UTF-8 character boundary)", column+1)
	case PositionEncodingUTF32:
		units := 0
		for i := range line {
			if units >= column {
				return i, nil
			}
			units++
		}
		if units >= column {
			return len(line), nil
		}
		return 0, fmt.Errorf("column %d beyond end of line (line is %d UTF-32 units)", column+1, units)
	default: // UTF-16
		units := 0
		for i, r := range line {
			if units >= column {
				return i, nil
			}
			if r >= 0x10000 {
				units += 2 // surrogate pair
			} else {
				units++
			}
		}
		if units >= column {
			return len(line), nil
		}
		return 0, fmt.Errorf("column %d beyond end of line (line is %d %s units)", column+1, units, NormalizePositionEncoding(enc).unitName())
	}
}

// EncodedLength returns the length of s in units of enc: bytes for
// UTF-8, UTF-16 code units for UTF-16 (and for the empty/unknown spec
// default), and runes for UTF-32. It is the inverse of
// ColumnToByteOffset for a prefix string: the column of the byte offset
// len(s) in s under enc.
func EncodedLength(s string, enc PositionEncoding) int {
	switch NormalizePositionEncoding(enc) {
	case PositionEncodingUTF8:
		return len(s)
	case PositionEncodingUTF32:
		return utf8.RuneCountInString(s)
	default:
		return UTF16Length(s)
	}
}

// UTF16Length returns the length of s in UTF-16 code units.
func UTF16Length(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}
