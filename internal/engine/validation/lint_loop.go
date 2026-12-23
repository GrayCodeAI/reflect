package validation

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LintLoop tells the agent about a syntax error right after the edit that made
// it, while it still knows what it wanted.
//
// It looks only at the edited file. Whatever needs the whole project, such as
// types and names from other files, belongs into the verification at the end
// of a turn: halfway through a change, a compiler complains about what the next
// edit is going to do.
type LintLoop struct {
	// MaxReflections is how often one file is reported until it is correct.
	MaxReflections int

	// Enabled controls whether the loop is active.
	Enabled bool

	mu       sync.Mutex
	reported map[string]int
}

const (
	syntaxTimeout   = 10 * time.Second
	maxSyntaxErrors = 5
)

// NewLintLoop creates a LintLoop with sensible defaults.
func NewLintLoop() *LintLoop {
	return &LintLoop{MaxReflections: 3, Enabled: true}
}

// AfterEdit checks a file whose content went from before to after and returns
// a message for the agent, or "" if there is nothing to say. An empty before
// stands for a new file. A file that was already broken when the agent came is
// left alone: it may be a template, or a dialect the check doesn't know.
func (ll *LintLoop) AfterEdit(ctx context.Context, path, before, after string) string {
	check := syntaxCheckFor(path)
	if ll == nil || !ll.Enabled || check == nil || after == "" {
		return ""
	}
	found := check(ctx, after)
	ll.mu.Lock()
	reported := ll.reported[path]
	if len(found) == 0 {
		delete(ll.reported, path)
	}
	ll.mu.Unlock()
	if len(found) == 0 || reported >= ll.MaxReflections || (reported == 0 && before != "" && len(check(ctx, before)) > 0) {
		return ""
	}
	ll.mu.Lock()
	if ll.reported == nil {
		ll.reported = make(map[string]int)
	}
	ll.reported[path]++
	ll.mu.Unlock()

	name := filepath.Base(path)
	var b strings.Builder
	fmt.Fprintf(&b, "The edit left a syntax error in %s:", path)
	for i, problem := range found {
		if i == maxSyntaxErrors {
			fmt.Fprintf(&b, "\n  and %d more", len(found)-i)
			break
		}
		fmt.Fprintf(&b, "\n  %s:%d: %s", name, problem.line, problem.text)
	}
	b.WriteString("\nCorrect it before you go on.")
	return b.String()
}

type syntaxError struct {
	line int
	text string
}

// syntaxCheckFor returns the check for a kind of file. A check only reports
// what it is sure of: nothing if its program is missing, too slow or fails in
// an unknown way.
func syntaxCheckFor(path string) func(context.Context, string) []syntaxError {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return goSyntax
	case ".py":
		return func(ctx context.Context, text string) []syntaxError {
			// -I: a file named ast.py in the project must not be run.
			return runSyntaxCheck(ctx, text, pythonErrorRe, "python3", "-I", "-c", pythonSyntax)
		}
	case ".js":
		return scriptSyntax
	case ".mjs":
		return func(ctx context.Context, text string) []syntaxError { return nodeSyntax(ctx, text, "module") }
	case ".cjs":
		return func(ctx context.Context, text string) []syntaxError { return nodeSyntax(ctx, text, "commonjs") }
	case ".sh", ".bash":
		return func(ctx context.Context, text string) []syntaxError {
			return runSyntaxCheck(ctx, text, bashErrorRe, "bash", "--norc", "-n")
		}
	case ".rb":
		return func(ctx context.Context, text string) []syntaxError {
			return runSyntaxCheck(ctx, text, rubyErrorRe, "ruby", "-c", "-")
		}
	}
	return nil
}

const pythonSyntax = `import ast, sys
try:
    ast.parse(sys.stdin.buffer.read())
except SyntaxError as e:
    sys.exit(f"syntax:{e.lineno or 0}: {e.msg}")`

var (
	pythonErrorRe = regexp.MustCompile(`(?m)^syntax:(\d+): (.+)$`)
	bashErrorRe   = regexp.MustCompile(`(?m)^bash: line (\d+): (.*(?:syntax error|unexpected).*)$`)
	rubyErrorRe   = regexp.MustCompile(`(?m)^-:(\d+): (.*syntax error.*)$`)
	nodeErrorRe   = regexp.MustCompile(`(?s)^.*?\[stdin\]:(\d+)\n.*?\n(SyntaxError: [^\n]+)`)
)

func goSyntax(_ context.Context, text string) []syntaxError {
	_, err := parser.ParseFile(token.NewFileSet(), "", text, parser.SkipObjectResolution)
	var list scanner.ErrorList
	if !errors.As(err, &list) {
		return nil
	}
	found := make([]syntaxError, 0, len(list))
	for _, e := range list {
		found = append(found, syntaxError{e.Pos.Line, e.Msg})
	}
	return found
}

// scriptSyntax checks a .js file, which can be a module or not. The wrong kind
// already fails at the first import, so the error further down is the real one.
func scriptSyntax(ctx context.Context, text string) []syntaxError {
	script := nodeSyntax(ctx, text, "commonjs")
	if len(script) == 0 {
		return nil
	}
	module := nodeSyntax(ctx, text, "module")
	if len(module) == 0 || module[0].line >= script[0].line {
		return module
	}
	return script
}

func nodeSyntax(ctx context.Context, text, kind string) []syntaxError {
	found := runSyntaxCheck(ctx, text, nodeErrorRe, "node", "--input-type="+kind, "--check", "-")
	if len(found) > 0 && strings.Contains(found[0].text, "'<'") {
		return nil // JSX, which many projects keep in .js files
	}
	return found
}

// runSyntaxCheck gives text to a program that reads a script without running
// it, and finds errors in its output with re: a line number and a message.
func runSyntaxCheck(ctx context.Context, text string, re *regexp.Regexp, program string, args ...string) []syntaxError {
	ctx, cancel := context.WithTimeout(ctx, syntaxTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...) // #nosec G204 -- fixed programs and arguments
	cmd.Stdin = strings.NewReader(text)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	var failed *exec.ExitError
	if !errors.As(err, &failed) || ctx.Err() != nil {
		return nil
	}
	var found []syntaxError
	for _, m := range re.FindAllSubmatch(out, -1) {
		line, _ := strconv.Atoi(string(m[1]))
		found = append(found, syntaxError{line, string(m[2])})
	}
	return found
}
