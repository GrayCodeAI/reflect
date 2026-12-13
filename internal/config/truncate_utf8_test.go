package config

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// Astral-plane fixture rune (4 bytes) and CJK fixture rune (3 bytes).
const (
	utf8Astral = "😀" // U+1F600, 4 bytes in UTF-8
	utf8CJK    = "界" // U+754C, 3 bytes in UTF-8
)

func TestInstructionTruncationUTF8BoundaryHelper(t *testing.T) {
	astralStr := "a" + utf8Astral + "b" // 1 + 4 + 1 bytes
	cjkStr := "x" + utf8CJK + utf8CJK + "y"
	cases := []struct {
		name string
		s    string
		n    int
		want string
	}{
		{"ascii", "hello", 3, "hel"},
		{"zero", astralStr, 0, ""},
		{"negative", astralStr, -3, ""},
		{"at first astral byte start", astralStr, 1, "a"},
		{"one byte into astral", astralStr, 2, "a"},
		{"two bytes into astral", astralStr, 3, "a"},
		{"three bytes into astral", astralStr, 4, "a"},
		{"astral complete", astralStr, 5, "a" + utf8Astral},
		{"whole string", astralStr, 6, astralStr},
		{"beyond length", astralStr, 100, astralStr},
		{"one byte into CJK", cjkStr, 2, "x"},
		{"two bytes into CJK", cjkStr, 3, "x"},
		{"CJK complete", cjkStr, 4, "x" + utf8CJK},
		{"second CJK partial", cjkStr, 6, "x" + utf8CJK},
		{"both CJK complete", cjkStr, 7, "x" + utf8CJK + utf8CJK},
		{"empty", "", 5, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncateToUTF8Boundary(tc.s, tc.n)
			if got != tc.want {
				t.Fatalf("truncateToUTF8Boundary(%q, %d) = %q (%d bytes), want %q (%d bytes)",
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

// The hierarchy formatter's mid-block budget cut must snap mid-rune
// cuts back to a boundary and report the post-snap delivered bytes.
func TestHierarchyFormatterRuneBoundaryAccounting(t *testing.T) {
	headerLen := len(hierarchyBlock(LoadedInstruction{Path: "/a.md", Content: ""}))
	cases := []struct {
		name      string
		multiRune string
		offset    int // bytes into the first multi-byte rune at the cut
	}{
		{"astral offset 1", utf8Astral, 1},
		{"astral offset 2", utf8Astral, 2},
		{"astral offset 3", utf8Astral, 3},
		{"cjk offset 1", utf8CJK, 1},
		{"cjk offset 2", utf8CJK, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := strings.Repeat("a", 10) + strings.Repeat(tc.multiRune, 10)
			files := []LoadedInstruction{{Path: "/a.md", Content: content}}
			block := hierarchyBlock(files[0])
			budget := headerLen + 10 + tc.offset
			got := FormatLoadedInstructionsWithReport(files, budget)
			wantDelivered := headerLen + 10
			if !utf8.ValidString(got.Text) {
				t.Fatalf("formatted text is not valid UTF-8: %q", got.Text)
			}
			if len(got.Delivered) != 1 {
				t.Fatalf("delivered entries = %d, want 1", len(got.Delivered))
			}
			d := got.Delivered[0]
			if d.DeliveredBytes != wantDelivered {
				t.Fatalf("DeliveredBytes = %d, want post-snap %d (budget %d)", d.DeliveredBytes, wantDelivered, budget)
			}
			if d.DeliveredBytes > budget {
				t.Fatalf("DeliveredBytes %d exceeds budget %d", d.DeliveredBytes, budget)
			}
			if d.FullyDelivered {
				t.Fatalf("partial delivery must not report FullyDelivered: %+v", d)
			}
			// Accounting exactness: the emitted text starts with a
			// block prefix of exactly DeliveredBytes bytes.
			if !strings.HasPrefix(got.Text, block[:wantDelivered]) {
				t.Fatalf("text %q does not start with the delivered %d-byte block prefix %q",
					got.Text, wantDelivered, block[:wantDelivered])
			}
			sum := 0
			for _, e := range got.Delivered {
				sum += e.DeliveredBytes
			}
			if sum != wantDelivered {
				t.Fatalf("delivered sum = %d, want exact %d", sum, wantDelivered)
			}
		})
	}
}

// The per-file hierarchy cap must snap and warn with the actual
// emitted prefix length.
func TestHierarchyPerFileCapRuneBoundary(t *testing.T) {
	content := strings.Repeat("a", MaxHierarchyFileBytes-2) + strings.Repeat(utf8Astral, 4)
	f, warnings := prepareHierarchyFile(
		ruleFile{path: "/repo/.reflect/rules/big.md", content: content},
		"/repo", HierarchyOptions{},
	)
	if !f.Truncated {
		t.Fatalf("expected Truncated, got %+v", f)
	}
	if !utf8.ValidString(f.Content) {
		t.Fatalf("per-file capped content is not valid UTF-8 (len %d)", len(f.Content))
	}
	wantPrefix := strings.Repeat("a", MaxHierarchyFileBytes-2)
	if !strings.HasPrefix(f.Content, wantPrefix) {
		t.Fatalf("content must be the snapped %d-byte prefix, got prefix len %d", len(wantPrefix), len(f.Content))
	}
	wantWarning := fmt.Sprintf("truncated to %d bytes", MaxHierarchyFileBytes-2)
	found := false
	for _, w := range warnings {
		if strings.Contains(w, wantWarning) {
			found = true
		}
		if strings.Contains(w, fmt.Sprintf("truncated to %d bytes", MaxHierarchyFileBytes)) {
			t.Fatalf("warning %q reports the nominal cap, want post-snap %q", w, wantWarning)
		}
	}
	if !found {
		t.Fatalf("warnings %v must contain %q", warnings, wantWarning)
	}
}

// Shared arithmetic for the 32 KiB total-cap sites: a 5000-byte target
// (1000 ASCII + 1000 astral runes) shed against 30001 bytes of ASCII
// filler keeps 2767 bytes nominally — 3 bytes into the 442nd astral
// rune — which snaps back to 2764 bytes (441 complete astral runes).
func utf8BoundaryTarget() (target, snapped string) {
	target = strings.Repeat("a", 1000) + strings.Repeat(utf8Astral, 1000)
	snapped = strings.Repeat("a", 1000) + strings.Repeat(utf8Astral, 441)
	return target, snapped
}

func TestInstructionTotalCapRuneBoundary(t *testing.T) {
	target, snapped := utf8BoundaryTarget()
	filler := strings.Repeat("b", 30001)
	files := []LoadedInstruction{
		{Path: "/low.md", Content: target},
		{Path: "/high.md", Content: filler},
	}
	applyInstructionTotalCap(files)
	if !utf8.ValidString(files[0].Content) {
		t.Fatalf("standalone total-cap content is not valid UTF-8 (len %d)", len(files[0].Content))
	}
	if files[0].Content != snapped {
		t.Fatalf("low file content len = %d, want snapped %d bytes", len(files[0].Content), len(snapped))
	}
	if !files[0].Truncated || files[0].Dropped {
		t.Fatalf("low file must be truncated, not dropped: %+v", files[0])
	}
	if files[1].Content != filler {
		t.Fatalf("higher-precedence file must stay intact, len = %d", len(files[1].Content))
	}
	if flags := strings.Join(loadedInstructionFlags(files[0]), ", "); !strings.Contains(flags, fmt.Sprintf("truncated (included %d bytes)", len(snapped))) {
		t.Fatalf("inspector flags = %q, want included %d bytes", flags, len(snapped))
	}
	if total := len(files[0].Content) + len(files[1].Content); total > maxInstructionTotalSize {
		t.Fatalf("total %d exceeds cap %d", total, maxInstructionTotalSize)
	}
}

func TestUnifiedInstructionBudgetRuneBoundaryClosures(t *testing.T) {
	t.Run("startup closure", func(t *testing.T) {
		target, snapped := utf8BoundaryTarget()
		startup := []LoadedInstruction{
			{Path: "/user.md", Content: target, User: true},
			{Path: "/proj.md", Content: strings.Repeat("b", 30001)},
		}
		applyUnifiedInstructionBudget(startup, nil, nil)
		if !utf8.ValidString(startup[0].Content) || startup[0].Content != snapped {
			t.Fatalf("user startup content len = %d valid=%v, want snapped %d valid",
				len(startup[0].Content), utf8.ValidString(startup[0].Content), len(snapped))
		}
		if !startup[0].Truncated || startup[0].Dropped {
			t.Fatalf("user file must be truncated, not dropped: %+v", startup[0])
		}
		if len(startup[1].Content) != 30001 {
			t.Fatalf("project filler must stay intact, len = %d", len(startup[1].Content))
		}
		if flags := strings.Join(loadedInstructionFlags(startup[0]), ", "); !strings.Contains(flags, fmt.Sprintf("included %d bytes", len(snapped))) {
			t.Fatalf("inspector flags = %q, want included %d bytes", flags, len(snapped))
		}
	})

	t.Run("cross-agent closure", func(t *testing.T) {
		target, snapped := utf8BoundaryTarget()
		cross := []CrossAgentInstruction{
			{Path: "/x/CLAUDE.md", Name: "CLAUDE.md", Format: "claude", Bytes: len(target), Content: target, Injected: len(target)},
		}
		rules := []LoadedInstruction{{Path: "/r.md", Content: strings.Repeat("r", 30001)}}
		applyUnifiedInstructionBudget(nil, cross, rules)
		rec := cross[0]
		if !utf8.ValidString(rec.Content) || rec.Content != snapped {
			t.Fatalf("cross content len = %d valid=%v, want snapped %d valid",
				len(rec.Content), utf8.ValidString(rec.Content), len(snapped))
		}
		if !rec.Truncated || rec.Dropped {
			t.Fatalf("cross record must be truncated, not dropped: %+v", rec)
		}
		if rec.Injected != len(snapped) || rec.Injected != len(rec.Content) {
			t.Fatalf("Injected = %d, want exact post-snap %d (len(Content) %d)", rec.Injected, len(snapped), len(rec.Content))
		}
		if len(rules[0].Content) != 30001 {
			t.Fatalf("rule filler must stay intact, len = %d", len(rules[0].Content))
		}
	})

	t.Run("rules closure", func(t *testing.T) {
		target, snapped := utf8BoundaryTarget()
		startup := []LoadedInstruction{{Path: "/proj.md", Content: strings.Repeat("b", 30001)}}
		rules := []LoadedInstruction{{Path: "/r.md", Content: target}}
		applyUnifiedInstructionBudget(startup, nil, rules)
		if !utf8.ValidString(rules[0].Content) || rules[0].Content != snapped {
			t.Fatalf("rule content len = %d valid=%v, want snapped %d valid",
				len(rules[0].Content), utf8.ValidString(rules[0].Content), len(snapped))
		}
		if !rules[0].Truncated || rules[0].Dropped {
			t.Fatalf("rule must be truncated, not dropped: %+v", rules[0])
		}
		if len(startup[0].Content) != 30001 {
			t.Fatalf("project filler must stay intact, len = %d", len(startup[0].Content))
		}
		if flags := strings.Join(loadedInstructionFlags(rules[0]), ", "); !strings.Contains(flags, fmt.Sprintf("included %d bytes", len(snapped))) {
			t.Fatalf("inspector flags = %q, want included %d bytes", flags, len(snapped))
		}
	})
}

// The primary loader's per-file cap (readInstructionFile) must snap.
func TestInstructionFileCapRuneBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	content := strings.Repeat("a", maxInstructionFileSize-2) + strings.Repeat(utf8Astral, 3)
	writeInstructionFile(t, path, content)
	f, ok := readInstructionFile(path, false)
	if !ok {
		t.Fatalf("readInstructionFile(%s) not ok", path)
	}
	if !f.Truncated || f.Bytes != len(content) {
		t.Fatalf("file = %+v, want truncated with original Bytes %d", f, len(content))
	}
	if !utf8.ValidString(f.Content) {
		t.Fatalf("per-file capped content is not valid UTF-8 (len %d)", len(f.Content))
	}
	if want := strings.Repeat("a", maxInstructionFileSize-2); f.Content != want {
		t.Fatalf("content len = %d, want snapped %d bytes", len(f.Content), len(want))
	}
}

// The cross-agent per-file cap must snap and report the post-snap
// length in Injected.
func TestCrossAgentInstructionPerFileCapRuneBoundary(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("a", maxAgentsMDSize-1) + strings.Repeat(utf8CJK, 3)
	writeInstructionFile(t, dir+"/CLAUDE.md", content)
	recs := loadCrossAgentInstructionsWithSettingsRecords(dir, Settings{})
	rec, found := func() (CrossAgentInstruction, bool) {
		for _, r := range recs {
			if r.Name == "CLAUDE.md" {
				return r, true
			}
		}
		return CrossAgentInstruction{}, false
	}()
	if !found {
		t.Fatalf("no CLAUDE.md record in %+v", recs)
	}
	if !utf8.ValidString(rec.Content) {
		t.Fatalf("cross-agent capped content is not valid UTF-8 (len %d)", len(rec.Content))
	}
	want := strings.Repeat("a", maxAgentsMDSize-1)
	if rec.Content != want {
		t.Fatalf("content len = %d, want snapped %d bytes", len(rec.Content), len(want))
	}
	if !rec.Truncated || rec.Injected != len(want) || rec.Injected != len(rec.Content) {
		t.Fatalf("record = %+v, want Truncated with Injected == %d", rec, len(want))
	}
}
