package tool

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/testutil"
)

// Astral-plane fixture rune (4 bytes) and CJK fixture rune (3 bytes).
const (
	truncAstral = "😀" // U+1F600
	truncCJK    = "界" // U+754C
)

// PowerShell keeps first-half + last-half; both cuts land mid-rune here and
// must snap (head back, tail forward) instead of tearing a rune.
func TestTruncatePowerShellOutputUTF8Boundary(t *testing.T) {
	const marker = "\n...(output truncated)...\n"
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{
			"astral both ends mid-rune",
			strings.Repeat(truncAstral, 10), 20,
			strings.Repeat(truncAstral, 2) + marker + strings.Repeat(truncAstral, 2),
		},
		{
			"cjk both ends mid-rune",
			strings.Repeat(truncCJK, 10), 20,
			strings.Repeat(truncCJK, 3) + marker + strings.Repeat(truncCJK, 3),
		},
		{"under cap unchanged", "short", 20, "short"},
		{"exact cap unchanged", strings.Repeat("a", 20), 20, strings.Repeat("a", 20)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncatePowerShellOutput(tc.in, tc.max)
			if got != tc.want {
				t.Fatalf("truncatePowerShellOutput(len=%d, %d) = %q, want %q", len(tc.in), tc.max, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result is not valid UTF-8: %q", got)
			}
		})
	}
}

// The 200_000-byte gh cap lands 2 bytes into an astral rune (and 1 byte
// into a CJK rune) in these fixtures; the kept prefix must snap back and
// the marker must follow the snapped prefix exactly.
func TestTruncateGitHubOutputUTF8Boundary(t *testing.T) {
	astral := strings.Repeat("a", 199_998) + strings.Repeat(truncAstral, 10)
	want := strings.Repeat("a", 199_998) + "\n[output truncated]"
	if got := truncateGitHubOutput(astral); got != want {
		t.Fatalf("astral cap: len=%d valid=%v, want snapped %d bytes + marker",
			len(got), utf8.ValidString(got), 199_998)
	}
	cjk := strings.Repeat("b", 199_999) + strings.Repeat(truncCJK, 5)
	wantCJK := strings.Repeat("b", 199_999) + "\n[output truncated]"
	if got := truncateGitHubOutput(cjk); got != wantCJK {
		t.Fatalf("cjk cap: len=%d valid=%v, want snapped %d bytes + marker",
			len(got), utf8.ValidString(got), 199_999)
	}
	if got := truncateGitHubOutput("small"); got != "small" {
		t.Fatalf("under cap changed: %q", got)
	}
}

func TestTruncateDiagnosticsOutputUTF8Boundary(t *testing.T) {
	in := strings.Repeat("a", 9998) + strings.Repeat(truncAstral, 10)
	want := strings.Repeat("a", 9998) + "\n... (truncated)"
	got := truncateDiagnosticsOutput(in)
	if got != want {
		t.Fatalf("len=%d valid=%v, want %d a's + marker (valid=%v)",
			len(got), utf8.ValidString(got), 9998, utf8.ValidString(want))
	}
	if got := truncateDiagnosticsOutput("clean"); got != "clean" {
		t.Fatalf("under cap changed: %q", got)
	}
}

// Real Execute path: the 50000-byte cap lands 2 bytes into an astral rune.
func TestWebFetchTool_TruncationUTF8Boundary(t *testing.T) {
	body := strings.Repeat("a", 49998) + strings.Repeat(truncAstral, 100)
	srv := testutil.NewLoopbackHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(body))
	}))
	defer srv.Close()

	var wf WebFetchTool
	input, _ := json.Marshal(map[string]string{"url": srv.URL})
	result, err := wf.Execute(WithSSRFSkip(context.Background()), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !utf8.ValidString(result) {
		t.Fatal("fetch result is not valid UTF-8 (torn rune at the 50000-byte cap)")
	}
	if !strings.Contains(result, strings.Repeat("a", 49998)+"\n... (truncated)") {
		t.Fatal("expected snapped 49998-byte prefix followed by the truncation marker")
	}
	if strings.Contains(result, truncAstral) {
		t.Fatal("partial astral rune leaked into the truncated fetch result")
	}
}

func TestCommitPromptDiffTruncationUTF8(t *testing.T) {
	gen := &CommitMessageGenerator{}
	diff := strings.Repeat("a", 2998) + strings.Repeat(truncAstral, 20)
	prompt := gen.buildPrompt(CommitContext{Diff: diff}, 72)
	if !utf8.ValidString(prompt) {
		t.Fatal("buildPrompt output is not valid UTF-8 (torn rune at the 3000-byte diff cap)")
	}
	if !strings.Contains(prompt, strings.Repeat("a", 2998)+"\n... (truncated)") {
		t.Fatal("expected snapped 2998-byte diff prefix followed by the truncation marker")
	}
}

func TestCommitParseResponseSubjectTruncationUTF8(t *testing.T) {
	gen := &CommitMessageGenerator{}
	// Subject bytes: "feat: " (6) + "aa" (2) + astral runes; maxLen 10 lands
	// 2 bytes into the first astral rune, so the subject snaps to 8 bytes.
	resp := "feat: aa" + strings.Repeat(truncAstral, 5)
	got := gen.parseResponse(resp, 10)
	if got != "feat: aa" {
		t.Fatalf("parseResponse = %q (%d bytes, valid=%v), want %q (8 bytes)",
			got, len(got), utf8.ValidString(got), "feat: aa")
	}
}

func TestAgentEnvelopeSummaryTruncationUTF8(t *testing.T) {
	output := strings.Repeat("a", 198) + strings.Repeat(truncAstral, 10)
	env := agentEnvelopeWithID("t", "ok", output)
	if !utf8.ValidString(env) {
		t.Fatalf("envelope is not valid UTF-8: %q", env)
	}
	var decoded struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal([]byte(env), &decoded); err != nil {
		t.Fatal(err)
	}
	// Cap 200 lands 2 bytes into the first astral rune (bytes 198-201);
	// the summary snaps back to the 198 a's.
	if decoded.Summary != strings.Repeat("a", 198) {
		t.Fatalf("summary len=%d valid=%v, want exactly 198 a's",
			len(decoded.Summary), utf8.ValidString(decoded.Summary))
	}
}

func TestGrepPreviewTruncationUTF8(t *testing.T) {
	// Budget for content is maxGrepPreviewBytes-len("…") = 4093; the cut
	// lands 3 bytes into the first astral rune (bytes 4090-4093).
	text := strings.Repeat("a", 4090) + strings.Repeat(truncAstral, 10)
	got := grepPreview(text)
	want := strings.Repeat("a", 4090) + "…"
	if got != want {
		t.Fatalf("grepPreview len=%d valid=%v, want %d a's + ellipsis",
			len(got), utf8.ValidString(got), 4090)
	}
	if len(got) > maxGrepPreviewBytes {
		t.Fatalf("grepPreview len=%d exceeds cap %d", len(got), maxGrepPreviewBytes)
	}
}
