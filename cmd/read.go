package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/spf13/cobra"
)

// read shows what the Read tool returns for a path:
// "read". A trailing :<start>-<end> or :<start>- selector picks a
// line range; :raw disables ACI windowing and returns the file
// verbatim. Local paths only (no URL/internal-URI handlers in
// reflect's tool; URLs are rejected honestly).

var readCmd = &cobra.Command{
	Use:   "read <path[:start-end|:raw]>",
	Short: "Show what the read tool returns for a path",
	Long: `Show what the Read tool returns for a path,
"read":

  reflect read src/foo.go
  reflect read src/foo.go:50-100
  reflect read src/foo.go:raw

Only local files are supported; URLs and internal URIs are not.`,
	Args: cobra.ExactArgs(1),
	RunE: runRead,
}

func init() {
	rootCmd.AddCommand(readCmd)
}

func runRead(cmd *cobra.Command, args []string) error {
	path, start, end, raw := parseReadSelector(args[0])
	if strings.Contains(path, "://") {
		return fmt.Errorf("read: URLs are not supported (local files only)")
	}
	input := map[string]any{"path": path}
	if start > 0 {
		input["start_line"] = start
	}
	if end > 0 {
		input["end_line"] = end
	}
	if raw {
		input["minify"] = false
		// raw is expressed by reading without windowing: FileReadTool
		// windows only when no range is given, so a full-range request
		// with minify off returns the file verbatim.
		input["start_line"] = 1
	}
	rawJSON, err := json.Marshal(input)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	ctx := tool.WithToolContext(cliCtx(cmd.Context()), &tool.ToolContext{
		WorkingDir:         wd,
		AllowedDirectories: addDirs,
	})
	out, err := (tool.FileReadTool{}).Execute(ctx, rawJSON)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), out)
	return nil
}

// parseReadSelector splits "path:50-100", "path:50-", "path:raw"
// into path and range. A trailing ":raw" only applies to the last
// colon segment, so Windows-style "C:\..." paths are unaffected
// (they contain a colon but not a ":raw"/numeric suffix).
func parseReadSelector(arg string) (path string, start, end int, raw bool) {
	idx := strings.LastIndex(arg, ":")
	if idx < 0 || idx == len(arg)-1 {
		return arg, 0, 0, false
	}
	suffix := arg[idx+1:]
	if suffix == "raw" {
		return arg[:idx], 0, 0, true
	}
	if n, err := parseRangeNumber(suffix); err == nil && n > 0 {
		// Single number = start line, read to end of file.
		return arg[:idx], n, 0, false
	}
	if strings.Contains(suffix, "-") {
		parts := strings.SplitN(suffix, "-", 2)
		s, err1 := parseRangeNumber(parts[0])
		e, err2 := parseRangeNumber(parts[1])
		if err1 == nil && s > 0 && (parts[1] == "" || (err2 == nil && e > 0)) {
			return arg[:idx], s, e, false
		}
	}
	return arg, 0, 0, false
}

func parseRangeNumber(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not a number: %q", s)
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}
