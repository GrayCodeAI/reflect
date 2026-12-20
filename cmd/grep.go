package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/spf13/cobra"
)

// grep searches for a regex pattern. It
// delegates to GrepTool (content mode, 200-match bound); --files and
// --count post-process its output so the tool itself stays the
// single implementation.

var (
	grepGlob  string
	grepLimit int
	grepFiles bool
	grepCount bool
	grepJSON  bool
)

var grepCmd = &cobra.Command{
	Use:   "grep [pattern] [path]",
	Short: "Search for a regex pattern in text files",
	Long: `Search for a regex pattern in text files,
"grep" (content mode via GrepTool):

  reflect grep TODO
  reflect grep "func main" ./cmd --glob '*.go'
  reflect grep "TODO" --files
  reflect grep "TODO" --count

Pattern defaults to "." when omitted; path defaults to ".".`,
	Args: cobra.MaximumNArgs(2),
	RunE: runGrep,
}

func init() {
	f := grepCmd.Flags()
	f.StringVarP(&grepGlob, "glob", "g", "", "filter files by glob pattern")
	f.IntVarP(&grepLimit, "limit", "l", 200, "max matches (tool bound)")
	f.BoolVarP(&grepFiles, "files", "f", false, "output file names only")
	f.BoolVarP(&grepCount, "count", "c", false, "output match counts per file")
	f.BoolVarP(&grepJSON, "json", "j", false, "output JSON")
	rootCmd.AddCommand(grepCmd)
}

func runGrep(cmd *cobra.Command, args []string) error {
	pattern := "."
	path := "."
	if len(args) > 0 {
		pattern = args[0]
	}
	if len(args) > 1 {
		path = args[1]
	}
	input := map[string]any{"pattern": pattern, "path": path}
	if grepGlob != "" {
		input["include"] = grepGlob
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	ctx := tool.WithToolContext(cliCtx(cmd.Context()), &tool.ToolContext{
		WorkingDir:         wd,
		AllowedDirectories: addDirs,
	})
	out, err := (tool.GrepTool{}).Execute(ctx, raw)
	if err != nil {
		return err
	}
	if grepJSON {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", grepToJSON(out, pattern, path))
		return nil
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), transformGrepOutput(out, grepFiles, grepCount))
	return nil
}

// transformGrepOutput reshapes GrepTool's "path:line: text" output
// into files-only or count-per-file views. Lines not matching the
// match shape (summaries, notes) pass through unchanged.
func transformGrepOutput(out string, filesOnly, count bool) string {
	if !filesOnly && !count {
		return out
	}
	seen := map[string]int{}
	var order []string
	for _, line := range splitGrepLines(out) {
		if p, _, ok := splitGrepMatch(line); ok {
			if _, dup := seen[p]; !dup {
				order = append(order, p)
			}
			seen[p]++
			continue
		}
		// Non-match lines (headers/notes) are dropped in reshaped views.
	}
	if filesOnly {
		outLines := make([]string, len(order))
		copy(outLines, order)
		return joinGrepLines(outLines)
	}
	outLines := make([]string, 0, len(order))
	for _, p := range order {
		outLines = append(outLines, fmt.Sprintf("%s: %d", p, seen[p]))
	}
	return joinGrepLines(outLines)
}

func splitGrepLines(s string) []string {
	var lines []string
	start := 0
	for i := range s {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func joinGrepLines(lines []string) string {
	out := ""
	for i, l := range lines {
		if i > 0 {
			out += "\n"
		}
		out += l
	}
	return out
}

// splitGrepMatch parses "  path:line: text" (leading spaces, as
// emitted by GrepTool). The line number is located from the end so
// paths containing colons still parse.
func splitGrepMatch(line string) (path string, lineNo int, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	// Find ":<digits>: " from the right.
	for i := len(trimmed) - 1; i >= 0; i-- {
		if trimmed[i] != ':' {
			continue
		}
		j := i - 1
		for j >= 0 && trimmed[j] >= '0' && trimmed[j] <= '9' {
			j--
		}
		if j < i-1 && j+1 < len(trimmed) && trimmed[i+1] == ' ' {
			n := 0
			for _, r := range trimmed[j+1 : i] {
				n = n*10 + int(r-'0')
			}
			return trimmed[:j], n, true
		}
	}
	return "", 0, false
}

func grepToJSON(out, pattern, path string) string {
	type match struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Text string `json:"text"`
	}
	var matches []match
	for _, line := range splitGrepLines(out) {
		if p, n, ok := splitGrepMatch(line); ok {
			text := ""
			if idx := indexOf(line, ": "); idx >= 0 {
				text = line[idx+2:]
			}
			matches = append(matches, match{Path: p, Line: n, Text: text})
		}
	}
	payload := map[string]any{
		"pattern": pattern,
		"path":    path,
		"matches": matches,
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}

func indexOf(s, sub string) int {
	if len(sub) == 0 || len(sub) > len(s) {
		return -1
	}
	for i := range len(s) - len(sub) + 1 {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
