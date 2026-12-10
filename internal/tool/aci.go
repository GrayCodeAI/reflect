package tool

// aci.go: agent-computer-interface (ACI) output shaping for tools whose
// output is shown to the model. Concepts from the SWE-agent ACI deck
// (windowed file viewer, filename-first search results, explicit
// "succeeded, no output") reimplemented here; no code copied.
//
// Shaping is lossless or explicitly windowed: grouped search results
// carry the same matches, and a windowed read names the exact range it
// silently elides so the caller can fetch it with offset/limit. Full
// content remains on disk and in session records.

import (
	"fmt"
	"strings"
)

// ACIWindowLines caps a single file-view window (the ACI viewer's
// hundred-line observation window).
const ACIWindowLines = 100

// ACISuccessNoOutput is the explicit message returned instead of an
// empty string when a command or search succeeds but produced nothing,
// so the model can tell "ran fine, nothing there" from "never ran".
const ACISuccessNoOutput = "succeeded, no output"

// ShapeEmptyOutput maps an empty (or whitespace-only) successful output
// to ACISuccessNoOutput; non-empty output passes through unchanged.
func ShapeEmptyOutput(output string) string {
	if strings.TrimSpace(output) == "" {
		return ACISuccessNoOutput
	}
	return output
}

// FormatLineWindow renders lines[startLine-1:endLine] (1-based,
// inclusive) as a numbered window, capped at ACIWindowLines lines. When
// the requested range is longer than the window, a file:range header and
// a continuation footer are added; short windows render exactly like the
// historical numbered-range format ("   2 | text").
func FormatLineWindow(path string, lines []string, startLine, endLine int) string {
	total := len(lines)
	if total == 0 {
		return ACISuccessNoOutput
	}
	start := startLine
	if start < 1 {
		start = 1
	}
	if start > total {
		start = total
	}
	end := endLine
	if end <= 0 || end > total {
		end = total
	}
	if end < start {
		end = start
	}
	shownEnd := end
	truncated := false
	if end-start+1 > ACIWindowLines {
		shownEnd = start + ACIWindowLines - 1
		truncated = true
	}

	var b strings.Builder
	if truncated {
		fmt.Fprintf(&b, "%s:%d-%d (of %d lines)\n", path, start, shownEnd, total)
	}
	for i := start - 1; i < shownEnd; i++ {
		fmt.Fprintf(&b, "%4d | %s\n", i+1, lines[i])
	}
	if truncated {
		fmt.Fprintf(&b, "[windowed: showing lines %d-%d of %d; read with offset=%d limit=%d for the rest]\n",
			start, shownEnd, total, shownEnd+1, end-shownEnd)
	}
	return b.String()
}
