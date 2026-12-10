package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FormatOnEditEnv gates format-after-edit. It is off unless the value is
// one of 1/true/yes/on (case-insensitive); unset keeps today's behaviour.
const FormatOnEditEnv = "REFLECT_LSP_FORMAT_ON_EDIT"

// FormatOnEditEnabled reports whether format-after-edit is enabled for the
// environment produced by getenv (pass os.Getenv in production).
func FormatOnEditEnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv(FormatOnEditEnv))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// FormattingOptions mirrors the LSP FormattingOptions subset Reflect sends.
type FormattingOptions struct {
	TabSize      int  `json:"tabSize"`
	InsertSpaces bool `json:"insertSpaces"`
}

// DocumentFormatting requests textDocument/formatting edits for uri.
// A server that does not support formatting returns an error (or null,
// which yields no edits and no error).
func (c *LSPClient) DocumentFormatting(ctx context.Context, uri string, opts FormattingOptions) ([]TextEdit, error) {
	result, err := c.call(ctx, "textDocument/formatting", map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri},
		"options":      opts,
	})
	if err != nil {
		return nil, err
	}
	if len(result) == 0 || string(result) == "null" {
		return nil, nil
	}
	var edits []TextEdit
	if err := json.Unmarshal(result, &edits); err != nil {
		return nil, fmt.Errorf("lsp: formatting response: %w", err)
	}
	return edits, nil
}

// FormatFile formats filePath in place via a transient LSP session:
// didOpen the current on-disk text, request formatting edits, apply them,
// and rewrite the file only if the result differs. It returns whether the
// file was changed. Extensions with no configured language server are a
// no-op (changed=false, err=nil). Callers should bound ctx; failures are
// returned for the caller to surface as non-fatal warnings.
func (m *LSPManager) FormatFile(ctx context.Context, filePath string) (bool, error) {
	if m == nil || m.config == nil {
		return false, fmt.Errorf("lsp: manager not configured")
	}
	lang := m.config.LanguageForExtension(filepath.Ext(filePath))
	if lang == "" {
		return false, nil
	}
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return false, err
	}
	var formatted string
	var haveFormatted bool
	err = m.ExecuteTransient(ctx, filepath.Dir(abs), abs, lang, false, func(client *LSPClient, uri string) error {
		edits, err := client.DocumentFormatting(ctx, uri, FormattingOptions{TabSize: 4, InsertSpaces: true})
		if err != nil {
			return err
		}
		if len(edits) == 0 {
			return nil
		}
		content, err := ReadBoundedSource(abs)
		if err != nil {
			return err
		}
		out, err := ApplyTextEditsWithEncoding(content, edits, client.PositionEncoding())
		if err != nil {
			return err
		}
		formatted, haveFormatted = out, true
		return nil
	})
	if err != nil || !haveFormatted {
		return false, err
	}
	original, err := ReadBoundedSource(abs)
	if err != nil {
		return false, err
	}
	if formatted == original {
		return false, nil
	}
	mode := os.FileMode(0o644)
	if info, statErr := os.Stat(abs); statErr == nil && info.Mode().Perm() != 0 {
		mode = info.Mode().Perm()
	}
	if err := os.WriteFile(abs, []byte(formatted), mode); err != nil {
		return false, err
	}
	return true, nil
}

// ApplyTextEdits applies LSP text edits to content, interpreting
// Character offsets as UTF-16 code units — the LSP spec default.
// Callers holding a negotiated client must use
// ApplyTextEditsWithEncoding with client.PositionEncoding() instead;
// this wrapper exists for callers (and tests) with no negotiated
// encoding. Edits are applied in reverse document order so earlier
// offsets stay valid; any edit outside the document is rejected
// rather than partially applied. CRLF content is normalised to LF
// for application and restored afterwards.
func ApplyTextEdits(content string, edits []TextEdit) (string, error) {
	return ApplyTextEditsWithEncoding(content, edits, PositionEncodingUTF16)
}

// ApplyTextEditsWithEncoding is ApplyTextEdits for a specific negotiated
// position encoding (see ColumnToByteOffset).
func ApplyTextEditsWithEncoding(content string, edits []TextEdit, enc PositionEncoding) (string, error) {
	if len(edits) == 0 {
		return content, nil
	}
	crlf := strings.Contains(content, "\r\n")
	work := content
	if crlf {
		work = strings.ReplaceAll(content, "\r\n", "\n")
	}
	lines := strings.Split(work, "\n")

	sorted := append([]TextEdit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i].Range.Start, sorted[j].Range.Start
		if a.Line != b.Line {
			return a.Line > b.Line
		}
		return a.Character > b.Character
	})

	for _, e := range sorted {
		start, err := positionOffset(lines, e.Range.Start, enc)
		if err != nil {
			return "", err
		}
		end, err := positionOffset(lines, e.Range.End, enc)
		if err != nil {
			return "", err
		}
		if end < start {
			return "", fmt.Errorf("lsp: edit end before start (%v)", e.Range)
		}
		// Re-join and splice by rune offset across the whole document slice:
		// offsets here are byte offsets into the joined text computed from
		// line lengths, so joining per edit keeps them consistent.
		joined := strings.Join(lines, "\n")
		if start > len(joined) || end > len(joined) {
			return "", fmt.Errorf("lsp: edit range %v out of bounds", e.Range)
		}
		replacement := e.NewText
		if crlf {
			replacement = strings.ReplaceAll(replacement, "\r\n", "\n")
		}
		joined = joined[:start] + replacement + joined[end:]
		lines = strings.Split(joined, "\n")
	}

	out := strings.Join(lines, "\n")
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, nil
}

// positionOffset converts an LSP position to a byte offset into the
// LF-joined document. Character is counted in the negotiated position
// encoding (UTF-16 by default; astral-plane runes count as two units).
func positionOffset(lines []string, pos Position, enc PositionEncoding) (int, error) {
	if pos.Line < 0 || pos.Line >= len(lines) {
		return 0, fmt.Errorf("lsp: edit line %d out of range (document has %d lines)", pos.Line, len(lines))
	}
	colOff, err := ColumnToByteOffset(lines[pos.Line], pos.Character, enc)
	if err != nil {
		return 0, fmt.Errorf("lsp: edit character %d out of range on line %d: %w", pos.Character, pos.Line, err)
	}
	off := 0
	for i := 0; i < pos.Line; i++ {
		off += len(lines[i]) + 1 // +1 for '\n'
	}
	off += colOff
	return off, nil
}
