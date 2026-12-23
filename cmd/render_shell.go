package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/spf13/cobra"
)

// render draws a session's transcript as plain text (or JSON),
// mirroring omp's "render" (the text form of the production
// transcript pipeline — no TUI repaint timing).
var (
	renderJSON     bool
	renderToolUse  bool
	renderThinking bool
	renderDir      string
)

var renderCmd = &cobra.Command{
	Use:   "render <session-id|path>",
	Short: "Render a session transcript as text",
	Long: `Render a saved session as a readable transcript, mirroring
omp's "render" (text form; repaint timing is a TUI concern):

  reflect render <session-id>
  reflect render --json <session-id>
  reflect render --tools <session-id>   include tool calls/results
  reflect render --thinking <session-id>  include thinking blocks

The session is loaded from the session store (or --dir).`,
	Args: cobra.ExactArgs(1),
	RunE: runRender,
}

func init() {
	renderCmd.Flags().BoolVar(&renderJSON, "json", false, "output JSON")
	renderCmd.Flags().BoolVar(&renderToolUse, "tools", false, "include tool calls and results")
	renderCmd.Flags().BoolVar(&renderThinking, "thinking", false, "include thinking blocks")
	renderCmd.Flags().StringVar(&renderDir, "dir", "", "session store directory")
	rootCmd.AddCommand(renderCmd)
}

func runRender(cmd *cobra.Command, args []string) error {
	var s *session.Session
	var err error
	if renderDir != "" {
		s, err = session.LoadFromDir(renderDir, args[0])
	} else {
		s, err = session.Load(args[0])
	}
	if err != nil {
		return fmt.Errorf("render: %w", err)
	}
	if renderJSON {
		out, err := json.MarshalIndent(s, "", "  ")
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(out))
		return nil
	}
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "# Session %s\n", s.ID)
	if s.Provider != "" || s.Model != "" {
		_, _ = fmt.Fprintf(&b, "provider: %s\nmodel: %s\n", s.Provider, s.Model)
	}
	if s.Unpriced {
		_, _ = fmt.Fprintln(&b, "spent: unknown")
	} else if s.SpentUSD > 0 {
		_, _ = fmt.Fprintf(&b, "spent: $%.4f\n", s.SpentUSD)
	}
	_, _ = fmt.Fprintf(&b, "messages: %d\n\n", len(s.Messages))
	for i, m := range s.Messages {
		_, _ = fmt.Fprintf(&b, "## [%d] %s\n", i+1, m.Role)
		if renderThinking && m.Thinking != "" {
			_, _ = fmt.Fprintf(&b, "<thinking>\n%s\n</thinking>\n", m.Thinking)
		}
		if m.Content != "" {
			_, _ = fmt.Fprintf(&b, "%s\n", m.Content)
		}
		if renderToolUse {
			for _, tc := range m.ToolUse {
				_, _ = fmt.Fprintf(&b, "[tool_use %s %s]\n", tc.Name, tc.ID)
			}
			for _, tr := range m.ToolResults {
				_, _ = fmt.Fprintf(&b, "[tool_result %s]\n", tr.ToolUseID)
			}
		}
		_, _ = fmt.Fprintln(&b)
	}
	_, _ = fmt.Fprint(cmd.OutOrStdout(), b.String())
	return nil
}

// shell is an interactive REPL that runs commands through the
// Bash tool, mirroring omp's "shell" (interactive shell console).
var (
	shellTimeout int
	shellNoExit  bool
)

var shellCmd = &cobra.Command{
	Use:   "shell",
	Short: "Interactive shell console (runs commands via the Bash tool)",
	Long: `Start an interactive shell console that runs each line
through reflect's Bash tool (same execution path as agents):

  reflect shell

Type a command and press Enter; "exit" or Ctrl-D ends the
session. Commands run in the current directory.`,
	Args: cobra.NoArgs,
	RunE: runShell,
}

func init() {
	shellCmd.Flags().IntVar(&shellTimeout, "timeout", 60, "per-command timeout in seconds")
	shellCmd.Flags().BoolVar(&shellNoExit, "no-exit", false, "do not exit on Ctrl-D (accept EOF lines as empty)")
	rootCmd.AddCommand(shellCmd)
}

func runShell(cmd *cobra.Command, _ []string) error {
	// Read lines from stdin (TTY or pipe); EOF ends the session.
	reader := bufio.NewReader(os.Stdin)
	for {
		_, _ = fmt.Fprint(cmd.OutOrStdout(), "reflect$ ")
		line, err := reader.ReadString('\n')
		line = strings.TrimSpace(line)
		if err != nil {
			if err.Error() == "EOF" && !shellNoExit {
				return nil
			}
			if line == "" {
				continue
			}
		}
		if line == "exit" || line == "quit" {
			return nil
		}
		if line == "" {
			continue
		}
		out, runErr := runBashLine(cmd.Context(), line)
		if out != "" {
			_, _ = fmt.Fprint(cmd.OutOrStdout(), out)
			if !strings.HasSuffix(out, "\n") {
				_, _ = fmt.Fprintln(cmd.OutOrStdout())
			}
		}
		if runErr != nil {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "error: %v\n", runErr)
		}
	}
}

func runBashLine(ctx context.Context, line string) (string, error) {
	raw, err := json.Marshal(map[string]any{"command": line, "timeout": shellTimeout})
	if err != nil {
		return "", err
	}
	wd, _ := os.Getwd()
	ctx = tool.WithToolContext(ctx, &tool.ToolContext{WorkingDir: wd})
	return (tool.BashTool{}).Execute(ctx, raw)
}
