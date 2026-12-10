package toolsafety

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Astral-plane fixture rune (4 bytes) and CJK fixture rune (3 bytes).
const (
	truncAstral = "😀" // U+1F600
	truncCJK    = "界" // U+754C
)

func TestTruncateToUTF8BoundaryHeadCut(t *testing.T) {
	astralStr := "a" + truncAstral + "b" // 1 + 4 + 1 bytes
	cjkStr := "x" + truncCJK + truncCJK + "y"
	cases := []struct {
		name string
		s    string
		n    int
		want string
	}{
		{"ascii", "hello", 3, "hel"},
		{"zero", astralStr, 0, ""},
		{"negative", astralStr, -3, ""},
		{"at astral start", astralStr, 1, "a"},
		{"one byte into astral", astralStr, 2, "a"},
		{"two bytes into astral", astralStr, 3, "a"},
		{"three bytes into astral", astralStr, 4, "a"},
		{"astral complete", astralStr, 5, "a" + truncAstral},
		{"whole string", astralStr, 6, astralStr},
		{"beyond length", astralStr, 100, astralStr},
		{"one byte into CJK", cjkStr, 2, "x"},
		{"two bytes into CJK", cjkStr, 3, "x"},
		{"CJK complete", cjkStr, 4, "x" + truncCJK},
		{"second CJK partial", cjkStr, 6, "x" + truncCJK},
		{"both CJK complete", cjkStr, 7, "x" + truncCJK + truncCJK},
		{"empty", "", 5, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := TruncateToUTF8Boundary(tc.s, tc.n)
			if got != tc.want {
				t.Fatalf("TruncateToUTF8Boundary(%q, %d) = %q (%d bytes), want %q (%d bytes)",
					tc.s, tc.n, got, len(got), tc.want, len(tc.want))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result %q is not valid UTF-8", got)
			}
			if tc.n >= 0 && len(got) > tc.n {
				t.Fatalf("result length %d exceeds cap %d (must never expand)", len(got), tc.n)
			}
		})
	}
}

func TestTruncateHeadTail(t *testing.T) {
	// 10 astral runes = 40 bytes; maxLen 10 -> half 5, the head cut lands
	// one byte into the 2nd rune and the tail window starts mid-rune.
	astrals := strings.Repeat(truncAstral, 10)
	// CJK straddling both cuts: 3+3 repeating, maxLen 8 -> half 4 (one byte
	// into the 2nd rune at the head; tail window starts mid-rune).
	cjkRun := strings.Repeat(truncCJK, 10)
	cases := []struct {
		name   string
		s      string
		maxLen int
		want   string
	}{
		{"short unchanged", "hello", 100, "hello"},
		{"exactly at cap unchanged", "hello", 5, "hello"},
		{"ascii head+tail", strings.Repeat("x", 100), 10, strings.Repeat("x", 5) + HeadTailMarker + strings.Repeat("x", 5)},
		{"astral straddles both cuts", astrals, 10, truncAstral + HeadTailMarker + truncAstral},
		{"cjk straddles both cuts", cjkRun, 8, truncCJK + HeadTailMarker + truncCJK},
		{"odd cap", astrals, 9, truncAstral + HeadTailMarker + truncAstral},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := TruncateHeadTail(tc.s, tc.maxLen)
			if got != tc.want {
				t.Fatalf("TruncateHeadTail(%d bytes, %d) = %q, want %q", len(tc.s), tc.maxLen, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result %q is not valid UTF-8", got)
			}
		})
	}
}

func TestTruncateTailToUTF8BoundaryTailCut(t *testing.T) {
	// Layout: a(1) 😀(4) b(1) 界(3) c(1) = 10 bytes; rune starts at 0,1,5,6,9.
	mixed := "a" + truncAstral + "b" + truncCJK + "c"
	astrals := strings.Repeat(truncAstral, 3) // rune starts at 0,4,8; 12 bytes
	cases := []struct {
		name string
		s    string
		n    int
		want string
	}{
		{"ascii", "hello", 3, "llo"},
		{"zero", mixed, 0, ""},
		{"negative", mixed, -2, ""},
		{"whole string", mixed, 10, mixed},
		{"beyond length", mixed, 100, mixed},
		{"window starts at astral", mixed, 9, truncAstral + "b" + truncCJK + "c"},
		{"window starts mid-astral snaps forward", mixed, 8, "b" + truncCJK + "c"},
		{"window starts mid-astral (deep)", mixed, 6, "b" + truncCJK + "c"},
		{"window starts at b", mixed, 5, "b" + truncCJK + "c"},
		{"window starts at CJK", mixed, 4, truncCJK + "c"},
		{"window starts mid-CJK snaps forward", mixed, 3, "c"},
		{"last byte only", mixed, 1, "c"},
		{"astrals window mid-rune", astrals, 11, strings.Repeat(truncAstral, 2)},
		{"astrals window near-mid-rune", astrals, 9, strings.Repeat(truncAstral, 2)},
		{"astrals last rune", astrals, 6, truncAstral},
		{"empty", "", 5, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := TruncateTailToUTF8Boundary(tc.s, tc.n)
			if got != tc.want {
				t.Fatalf("TruncateTailToUTF8Boundary(%q, %d) = %q (%d bytes), want %q (%d bytes)",
					tc.s, tc.n, got, len(got), tc.want, len(tc.want))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result %q is not valid UTF-8", got)
			}
			if tc.n >= 0 && len(got) > tc.n {
				t.Fatalf("result length %d exceeds cap %d (must never expand)", len(got), tc.n)
			}
			// The kept window is always a suffix of the input.
			if !strings.HasSuffix(tc.s, got) {
				t.Fatalf("result %q is not a suffix of %q", got, tc.s)
			}
		})
	}
}
