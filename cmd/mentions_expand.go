package cmd

// mentions_expand.go: expansion of typed @-mentions (@file, @symbol,
// @diff, @url) at the composer/input layer. This is the only wiring
// point: handleMentions (cmd/mentions.go) is called from
// submitUserMessage before the prompt reaches the session, so the
// instruction loader in internal/config is untouched (a parallel
// workstream owns it). Concepts only (Aider/Continue @-mentions,
// SWE-agent ACI windows); no third-party code.
//
// Every expansion is bounded: maxMentionBytes per mention and
// maxMentionLines, against at most mentionReadCapBytes read from disk
// (mirroring the Read tool's 10 MiB cap in internal/tool/file_read.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	ctxrepomap "github.com/GrayCodeAI/reflect/internal/context/repomap"
	"github.com/GrayCodeAI/reflect/internal/mention"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

const (
	// maxMentionBytes caps one expanded mention's content.
	maxMentionBytes = 50_000
	// maxMentionLines caps one expanded mention's line count.
	maxMentionLines = 1000
	// mentionReadCapBytes mirrors the Read tool's maxFileSize.
	mentionReadCapBytes = 10 << 20
	// maxSymbolMatches caps definition sites expanded per @symbol.
	maxSymbolMatches = 3
)

// Stub points so tests can exercise expansion without network/git.
var (
	mentionWebFetch = func(ctx context.Context, url string) (string, error) {
		in, _ := json.Marshal(map[string]string{"url": url})
		return tool.WebFetchTool{}.Execute(ctx, in)
	}
	mentionValidateURL = tool.ValidateURLPublic
	mentionGitDiff     = func(ctx context.Context, cwd, base string) (string, error) {
		args := []string{"diff", "--no-color"}
		if base != "" {
			args = append(args, base)
		}
		cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- fixed git binary; base validated against a strict pattern by the caller
		cmd.Dir = cwd
		out, err := cmd.Output()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && len(ee.Stderr) > 0 {
				return "", fmt.Errorf("git diff: %s", strings.TrimSpace(string(ee.Stderr)))
			}
			return "", fmt.Errorf("git diff: %w", err)
		}
		return string(out), nil
	}
)

// expandMention expands one typed mention into a context block. On
// failure it returns an error suitable for an error notice; the mention
// token is still removed from the prompt by the caller.
func expandMention(ctx context.Context, m mention.TypedMention, cwd string) (string, error) {
	switch m.Kind {
	case mention.KindSymbol:
		return expandSymbolMention(ctx, m.Value, cwd)
	case mention.KindDiff:
		return expandDiffMention(ctx, m.Value, cwd)
	case mention.KindURL:
		return expandURLMention(ctx, m.Value)
	default:
		return expandFileMention(m.Value, cwd)
	}
}

var mentionLineRangeRe = regexp.MustCompile(`^(.+?)(?::(\d+)(?:-(\d+)|:(\d+))?|#L?(\d+)(?:-(\d+))?)?$`)

// parseFileMentionValue splits "path[:start[-end]|#Lstart-end]" into
// path and optional 1-based line range (start<=end; a lone number is a
// single line).
func parseFileMentionValue(v string) (path string, start, end int) {
	m := mentionLineRangeRe.FindStringSubmatch(v)
	if m == nil {
		return v, 0, 0
	}
	path = m[1]
	num := func(s string) int {
		n, _ := strconv.Atoi(s)
		return n
	}
	for _, g := range []string{m[2], m[5]} {
		if g != "" {
			start = num(g)
			break
		}
	}
	for _, g := range []string{m[3], m[4], m[6]} {
		if g != "" {
			end = num(g)
			break
		}
	}
	if start > 0 && end == 0 {
		end = start
	}
	if start > 0 && end < start {
		end = start
	}
	return path, start, end
}

func expandFileMention(value, cwd string) (string, error) {
	rawPath, startLine, endLine := parseFileMentionValue(value)
	if rawPath == "" {
		return "", fmt.Errorf("empty @file mention")
	}
	resolved := rawPath
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(cwd, resolved)
	}
	resolved = filepath.Clean(resolved)
	// Same sensitive-path block as the Read tool and the legacy
	// handleMentions: never inject a blocked path into context.
	if reason := tool.IsSensitivePath(resolved); reason != "" {
		return "", fmt.Errorf("refused to read @%s: %s", rawPath, reason)
	}
	data, err := readMentionFile(resolved)
	if err != nil {
		return "", fmt.Errorf("could not read @%s: %w", rawPath, err)
	}
	if tool.IsBinaryContent(data) {
		return "", fmt.Errorf("refused to read @%s: binary content", rawPath)
	}
	lines := splitMentionLines(string(data))
	if startLine > 0 {
		if startLine > len(lines) {
			return "", fmt.Errorf("could not read @%s: start line %d exceeds file length %d", rawPath, startLine, len(lines))
		}
		window := tool.FormatLineWindow(resolved, lines, startLine, endLine)
		window, _ = capMentionContent(window)
		return fmt.Sprintf("--- File: %s (lines %d-%d) ---\n%s\n--- End of %s ---", resolved, startLine, min(endLine, len(lines)), window, resolved), nil
	}
	content, truncated := capMentionContent(string(data))
	if truncated {
		content += "\n... (truncated, mention cap reached)"
	}
	return fmt.Sprintf("--- File: %s ---\n%s\n--- End of %s ---", resolved, content, resolved), nil
}

func readMentionFile(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- user-mentioned file, sensitive-path checked by caller
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("is a directory")
	}
	return io.ReadAll(io.LimitReader(f, mentionReadCapBytes))
}

// splitMentionLines splits content into lines without the phantom final
// element a trailing newline produces.
func splitMentionLines(s string) []string {
	lines := strings.Split(s, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

var symbolNameRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*(\.[A-Za-z_$][\w$]*)?$`)

func expandSymbolMention(ctx context.Context, name, cwd string) (string, error) {
	if !symbolNameRe.MatchString(name) {
		return "", fmt.Errorf("invalid @symbol name %q", name)
	}
	g, err := ctxrepomap.Build(cwd)
	if err != nil {
		return "", fmt.Errorf("could not look up @symbol:%s: %w", name, err)
	}
	locs := g.FindSymbol(name)
	if len(locs) == 0 && strings.Contains(name, ".") {
		parts := strings.Split(name, ".")
		locs = g.FindSymbol(parts[len(parts)-1])
	}
	if len(locs) == 0 {
		return "", fmt.Errorf("symbol %q not found in %s", name, cwd)
	}
	if len(locs) > maxSymbolMatches {
		locs = locs[:maxSymbolMatches]
	}
	var parts []string
	for _, loc := range locs {
		full := loc.Path
		if !filepath.IsAbs(full) {
			full = filepath.Join(cwd, filepath.FromSlash(loc.Path))
		}
		if reason := tool.IsSensitivePath(full); reason != "" {
			return "", fmt.Errorf("refused to read @symbol:%s: %s", name, reason)
		}
		data, err := readMentionFile(full)
		if err != nil {
			return "", fmt.Errorf("could not read @symbol:%s in %s: %w", name, loc.Path, err)
		}
		lines := splitMentionLines(string(data))
		line := loc.Line
		if line <= 0 {
			line = findSymbolLine(lines, name)
		}
		if line <= 0 {
			line = 1
		}
		start := max(1, line-2)
		window := tool.FormatLineWindow(full, lines, start, line+40)
		window, _ = capMentionContent(window)
		parts = append(parts, fmt.Sprintf("--- Symbol: %s (%s) ---\n%s:%d\n%s\n--- End of %s ---", name, loc.Kind, full, line, window, name))
	}
	return strings.Join(parts, "\n\n"), nil
}

func findSymbolLine(lines []string, name string) int {
	short := name
	if i := strings.LastIndex(short, "."); i >= 0 {
		short = short[i+1:]
	}
	for i, l := range lines {
		if strings.Contains(l, short) {
			return i + 1
		}
	}
	return 0
}

var diffBaseRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

func expandDiffMention(ctx context.Context, base, cwd string) (string, error) {
	label := "working tree"
	if base != "" {
		if !diffBaseRe.MatchString(base) || strings.Contains(base, "..") {
			return "", fmt.Errorf("invalid @diff base %q", base)
		}
		label = "against " + base
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	diff, err := mentionGitDiff(ctx, cwd, base)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(diff) == "" {
		return fmt.Sprintf("--- Diff (%s) ---\n%s\n--- End of diff ---", label, tool.ACISuccessNoOutput), nil
	}
	content, truncated := capMentionContent(diff)
	if truncated {
		content += "\n... (truncated, mention cap reached)"
	}
	return fmt.Sprintf("--- Diff (%s) ---\n%s\n--- End of diff ---", label, content), nil
}

func expandURLMention(ctx context.Context, rawURL string) (string, error) {
	if rawURL == "" {
		return "", fmt.Errorf("empty @url mention")
	}
	// SSRF guard reuse: the same public-URL validation WebFetch applies,
	// before any fetch happens.
	if _, _, err := mentionValidateURL(ctx, rawURL); err != nil {
		return "", fmt.Errorf("refused @url:%s: %w", rawURL, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	content, err := mentionWebFetch(ctx, rawURL)
	if err != nil {
		return "", fmt.Errorf("could not fetch @url:%s: %w", rawURL, err)
	}
	content, truncated := capMentionContent(content)
	if truncated {
		content += "\n... (truncated, mention cap reached)"
	}
	return fmt.Sprintf("--- URL: %s ---\n%s\n--- End of URL ---", rawURL, content), nil
}

// capMentionContent bounds expanded content by lines then bytes,
// backing off to a UTF-8 boundary. The second result reports whether
// anything was cut.
func capMentionContent(content string) (string, bool) {
	truncated := false
	if lines := strings.Split(content, "\n"); len(lines) > maxMentionLines {
		content = strings.Join(lines[:maxMentionLines], "\n")
		truncated = true
	}
	if len(content) > maxMentionBytes {
		cut := content[:maxMentionBytes]
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		content = cut
		truncated = true
	}
	return content, truncated
}
