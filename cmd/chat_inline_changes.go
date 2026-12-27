package cmd

import (
	"fmt"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

// Compute the edit script once when a tool finishes. Never re-read the file
// during redraws: a different edit may already have landed. The product of
// the input lengths bounds the line diff's quadratic allocation.
func inlineChanges(changes []engine.FileChange) string {
	var b strings.Builder
	for i, change := range changes {
		if i == 5 {
			fmt.Fprintf(&b, "… %d more files · /diff checkpoint\n", len(changes)-i)
			break
		}
		kind := "Edited"
		switch {
		case change.Created:
			kind = "Created"
		case change.Deleted:
			kind = "Deleted"
		}
		fmt.Fprintf(&b, "%s %s · line %d\n", kind, singleLineActivity(shortenHomePath(change.Path)), change.Line)
		if change.Old == change.New {
			continue
		}
		if len(change.Old)+len(change.New) > 64<<10 || strings.Count(change.Old, "\n")+strings.Count(change.New, "\n") > 700 {
			b.WriteString("… large change · /diff checkpoint\n")
			continue
		}
		old := strings.SplitAfter(change.Old, "\n")
		now := strings.SplitAfter(change.New, "\n")
		old = trimLastEmpty(old)
		now = trimLastEmpty(now)
		a, n := 0, 0
		for line, op := range computeLineDiff(old, now) {
			if line == 16 {
				b.WriteString("… /diff checkpoint for the full patch\n")
				break
			}
			var text string
			switch op {
			case 'd':
				text = "- " + old[a]
				a++
			case 'i':
				text = "+ " + now[n]
				n++
			default:
				text = "  " + old[a]
				a++
				n++
			}
			if !strings.HasSuffix(text, "\n") {
				text += " " + icons.Glyph("return") + " missing"
			}
			b.WriteString(clipFooterLine(sanitizeDisplay(strings.TrimSuffix(text, "\n")), 300))
			b.WriteByte('\n')
		}
	}
	return sanitizeDisplay(b.String())
}

func trimLastEmpty(lines []string) []string {
	if lines[len(lines)-1] == "" {
		return lines[:len(lines)-1]
	}
	return lines
}

func renderInlineChanges(preview string, width int) string {
	var b strings.Builder
	for line := range strings.Lines(preview) {
		color := ansiFileBlue
		switch line[0] {
		case '+':
			color = ansiDone
		case '-':
			color = ansiCoral
		case ' ':
			color = ansiGrayDim
		}
		text := clipFooterLine(strings.TrimSuffix(line, "\n"), max(1, width-2))
		b.WriteString("  " + color + text + ansiReset + "\n")
	}
	return b.String()
}
