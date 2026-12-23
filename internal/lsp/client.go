package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

// DiagnosticSeverity represents LSP diagnostic severity levels.
type DiagnosticSeverity int

const (
	SeverityError       DiagnosticSeverity = 1
	SeverityWarning     DiagnosticSeverity = 2
	SeverityInformation DiagnosticSeverity = 3
	SeverityHint        DiagnosticSeverity = 4
)

// Diagnostic represents an LSP diagnostic.
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity"`
	Code     string `json:"code,omitempty"`
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

// UnmarshalJSON also accepts a number as the code. The protocol allows both,
// and TypeScript servers send numbers.
func (d *Diagnostic) UnmarshalJSON(data []byte) error {
	type plain Diagnostic
	wire := struct {
		*plain
		Code json.RawMessage `json:"code"`
	}{plain: (*plain)(d)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if len(wire.Code) > 0 && json.Unmarshal(wire.Code, &d.Code) != nil {
		d.Code = string(wire.Code)
	}
	return nil
}

// Range represents an LSP range.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Position represents an LSP position.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Location represents an LSP location.
type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// SymbolInformation represents an LSP symbol.
type SymbolInformation struct {
	Name          string   `json:"name"`
	Kind          int      `json:"kind"`
	Location      Location `json:"location"`
	ContainerName string   `json:"containerName,omitempty"`
}

// WorkspaceEdit represents an LSP workspace edit.
type WorkspaceEdit struct {
	Changes map[string][]TextEdit `json:"changes,omitempty"`
}

// TextEdit represents an LSP text edit.
type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

// RenameCapabilities describes rename support.
type RenameCapabilities struct {
	PrepareSupport bool `json:"prepareSupport,omitempty"`
}

// LSPClient communicates with a single language server subprocess.
type LSPClient struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   *bufio.Reader
	mu       sync.Mutex
	nextID   atomic.Int64
	pending  map[interface{}]chan json.RawMessage
	closed   atomic.Bool
	language string
	// positionEncoding is the encoding negotiated at initialize time
	// (UTF-16 unless the server declares an offered encoding). The zero
	// value is treated as UTF-16 by PositionEncoding.
	positionEncoding PositionEncoding

	// exited is set once the server's output has ended. starterDone closes a
	// little earlier when the call that started the server ends, because the
	// process is killed with it.
	exited      atomic.Bool
	starterDone <-chan struct{}
}

// PositionEncoding returns the position encoding negotiated with this
// server. Clients that never completed negotiation (zero value, or a
// server that ignored the capability) report the spec default, UTF-16.
func (c *LSPClient) PositionEncoding() PositionEncoding {
	if c == nil {
		return PositionEncodingUTF16
	}
	return NormalizePositionEncoding(c.positionEncoding)
}

// initializeParams builds the `initialize` request params, including
// the offered position encodings (UTF-16 first, then UTF-8; see
// OfferedPositionEncodings). Extracted so the wire offer is
// unit-testable without spawning a server.
func initializeParams() map[string]interface{} {
	offered := OfferedPositionEncodings()
	encodings := make([]string, len(offered))
	for i, enc := range offered {
		encodings[i] = string(enc)
	}
	return map[string]interface{}{
		"processId": nil,
		"capabilities": map[string]interface{}{
			"general": map[string]interface{}{
				"positionEncodings": encodings,
			},
			"textDocument": map[string]interface{}{
				"definition":         map[string]interface{}{"dynamicRegistration": false},
				"references":         map[string]interface{}{"dynamicRegistration": false},
				"documentSymbol":     map[string]interface{}{"dynamicRegistration": false},
				"rename":             map[string]interface{}{"dynamicRegistration": false, "prepareSupport": true},
				"hover":              map[string]interface{}{"dynamicRegistration": false},
				"formatting":         map[string]interface{}{"dynamicRegistration": false},
				"publishDiagnostics": map[string]interface{}{"relatedInformation": false},
			},
		},
	}
}

// NewLSPClient starts a language server subprocess and initializes the LSP protocol.
func NewLSPClient(ctx context.Context, lang string, cfg ServerConfig) (*LSPClient, error) {
	args := cfg.Args
	cmd := exec.CommandContext(ctx, cfg.Command, args...) // #nosec G204 -- cfg comes from trusted LSP server config (built-in defaults or user/project lsp.json), not external input
	cmd.Env = ScrubEnvironment(nil, cfg.Env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp: stdout pipe: %w", err)
	}
	if startErr := procgroup.Start(cmd); startErr != nil {
		return nil, fmt.Errorf("lsp: start %s: %w", cfg.Command, startErr)
	}

	c := &LSPClient{
		cmd:         cmd,
		stdin:       stdin,
		stdout:      bufio.NewReader(stdout),
		pending:     make(map[interface{}]chan json.RawMessage),
		starterDone: ctx.Done(),
		language:    lang,
	}

	// Start read loop
	go c.readLoop()

	// Initialize
	initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	initResult, err := c.call(initCtx, "initialize", initializeParams())
	if err != nil {
		_ = KillProcessTree(cmd)
		return nil, fmt.Errorf("lsp: initialize %s: %w", lang, err)
	}
	c.positionEncoding = positionEncodingFromInitializeResult(initResult)

	// Send initialized notification
	_ = c.notify("initialized", map[string]interface{}{})

	return c, nil
}

// errServerExited is the error of a call whose server is gone.
var errServerExited = errors.New("lsp: language server exited")

// ResponseError is a server's refusal to answer a request, such as a method it
// does not support. The server itself is fine.
type ResponseError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *ResponseError) Error() string { return fmt.Sprintf("%s (code %d)", e.Message, e.Code) }

// alive reports whether the server can still answer.
func (c *LSPClient) alive() bool {
	select {
	case <-c.starterDone:
		return false
	default:
		return !c.exited.Load() && !c.closed.Load()
	}
}

// serverGone ends the calls that still wait for an answer.
func (c *LSPClient) serverGone() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.exited.Store(true)
	for id, ch := range c.pending {
		delete(c.pending, id)
		close(ch)
	}
}

func (c *LSPClient) readLoop() {
	defer c.serverGone()
	// LSP uses Content-Length framed messages: "Content-Length: N\r\n\r\n<N bytes>".
	// We read line-by-line for headers, then read exactly N bytes for the body.
	// This correctly handles pretty-printed JSON (embedded newlines) that a
	// naive line-by-line parser would fragment.
	for {
		// Read the header block line by line.
		var contentLength int
		for {
			line, err := c.stdout.ReadString('\n')
			if err != nil {
				return
			}
			// Headers are terminated by an empty line.
			if line == "\r\n" || line == "\n" {
				break
			}
			header := strings.TrimSpace(line)
			if strings.HasPrefix(header, "Content-Length:") {
				n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(header, "Content-Length:")))
				if err == nil && n > 0 {
					contentLength = n
				}
				continue
			}
			// Any other header (e.g. Content-Type) — keep reading headers.
		}

		if contentLength == 0 {
			// No Content-Length header found — skip this frame and keep reading.
			continue
		}

		// Read exactly contentLength bytes for the JSON-RPC body.
		body := make([]byte, contentLength)
		if _, err := io.ReadFull(c.stdout, body); err != nil {
			return
		}

		var msg struct {
			ID     interface{} `json:"id"`
			Method string      `json:"method,omitempty"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			continue
		}

		// A request from the server has an ID of its own numbering, which may
		// equal one of ours. It waits for an answer, and there is none to give:
		// Reflect offers no client methods.
		if msg.ID != nil && msg.Method != "" {
			go func() { _ = c.refuse(msg.ID, msg.Method) }()
			continue
		}

		// Response to a request
		if msg.ID != nil {
			// JSON numbers decode to float64, but callers register pending
			// channels under int64 ids; as interface{} map keys float64(1)
			// and int64(1) are different keys, so normalize integral ids
			// back to int64 or every response would be dropped.
			key := msg.ID
			if f, ok := msg.ID.(float64); ok && f == float64(int64(f)) {
				key = int64(f)
			}
			c.mu.Lock()
			ch, ok := c.pending[key]
			if ok {
				delete(c.pending, key)
			}
			c.mu.Unlock()
			if ok {
				ch <- body
			}
			continue
		}

		// Server notification (e.g., publishDiagnostics)
		if msg.Method != "" {
			// Diagnostics are handled by the caller; we just log them.
			if msg.Method == "textDocument/publishDiagnostics" {
				slog.Debug("lsp: diagnostics notification", "language", c.language)
			}
		}
	}
}

func (c *LSPClient) call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	if c.closed.Load() {
		return nil, fmt.Errorf("lsp: client closed")
	}

	id := c.nextID.Add(1)
	req := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}

	ch := make(chan json.RawMessage, 1)
	c.mu.Lock()
	if c.exited.Load() {
		c.mu.Unlock()
		return nil, errServerExited
	}
	c.pending[id] = ch
	c.mu.Unlock()

	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	// Write with Content-Length header (LSP requires it)
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(data))
	c.mu.Lock()
	_, err = c.stdin.Write([]byte(header))
	if err == nil {
		_, err = c.stdin.Write(data)
	}
	c.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("lsp: write: %w", err)
	}

	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	case body, ok := <-ch:
		if !ok {
			return nil, errServerExited
		}
		var response struct {
			Result json.RawMessage `json:"result"`
			Error  *ResponseError  `json:"error"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("lsp: %s: %w", method, err)
		}
		if response.Error != nil {
			return nil, fmt.Errorf("lsp: %s: %w", method, response.Error)
		}
		return response.Result, nil
	}
}

func (c *LSPClient) notify(method string, params interface{}) error {
	req := map[string]interface{}{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	return c.send(req)
}

// refuse answers a request of the server with "method not found".
func (c *LSPClient) refuse(id interface{}, method string) error {
	return c.send(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   ResponseError{Code: -32601, Message: "method not found: " + method},
	})
}

// send writes one message.
func (c *LSPClient) send(msg interface{}) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(data))
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.stdin.Write([]byte(header))
	if err == nil {
		_, err = c.stdin.Write(data)
	}
	return err
}

// DidOpen notifies the language server that a document was opened with initial text.
func (c *LSPClient) DidOpen(ctx context.Context, uri, languageID string, version int, text string) error {
	return c.notify("textDocument/didOpen", map[string]interface{}{
		"textDocument": map[string]interface{}{
			"uri":        uri,
			"languageId": languageID,
			"version":    version,
			"text":       text,
		},
	})
}

// DidClose notifies the language server that a document was closed.
func (c *LSPClient) DidClose(ctx context.Context, uri string) error {
	return c.notify("textDocument/didClose", map[string]interface{}{
		"textDocument": map[string]interface{}{
			"uri": uri,
		},
	})
}

// Close shuts down the language server.
func (c *LSPClient) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	_ = c.notify("shutdown", nil)
	_ = c.notify("exit", nil)
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.cmd != nil {
		_ = KillProcessTree(c.cmd)
		if c.cmd.Process != nil {
			WaitForProcessQuiescence(c.cmd.Process.Pid, 2*time.Second)
		}
	}
	return nil
}

// Language returns the language this client serves.
func (c *LSPClient) Language() string {
	return c.language
}

// Diagnostics requests diagnostics for a file.
func (c *LSPClient) Diagnostics(ctx context.Context, uri string) ([]Diagnostic, error) {
	result, err := c.call(ctx, "textDocument/diagnostic", map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri},
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []Diagnostic `json:"items"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		// Some servers return diagnostics as a flat array
		var items []Diagnostic
		if err2 := json.Unmarshal(result, &items); err2 == nil {
			return items, nil
		}
		return nil, fmt.Errorf("lsp: diagnostics response: %w", err)
	}
	return resp.Items, nil
}

// GotoDefinition finds the definition of a symbol at a position.
func (c *LSPClient) GotoDefinition(ctx context.Context, uri string, line, char int) ([]Location, error) {
	result, err := c.call(ctx, "textDocument/definition", map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri},
		"position":     map[string]interface{}{"line": line, "character": char},
	})
	if err != nil {
		return nil, err
	}
	// Result can be a single Location or array
	var locs []Location
	if err := json.Unmarshal(result, &locs); err != nil {
		var loc Location
		if err2 := json.Unmarshal(result, &loc); err2 == nil {
			return []Location{loc}, nil
		}
	}
	return locs, nil
}

// FindReferences finds all references to a symbol at a position.
func (c *LSPClient) FindReferences(ctx context.Context, uri string, line, char int) ([]Location, error) {
	result, err := c.call(ctx, "textDocument/references", map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri},
		"position":     map[string]interface{}{"line": line, "character": char},
		"context":      map[string]interface{}{"includeDeclaration": true},
	})
	if err != nil {
		return nil, err
	}
	var locs []Location
	if err := json.Unmarshal(result, &locs); err != nil {
		return nil, nil
	}
	return locs, nil
}

// DocumentSymbol returns all symbols in a document.
func (c *LSPClient) DocumentSymbol(ctx context.Context, uri string) ([]SymbolInformation, error) {
	result, err := c.call(ctx, "textDocument/documentSymbol", map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri},
	})
	if err != nil {
		return nil, err
	}
	var symbols []SymbolInformation
	if err := json.Unmarshal(result, &symbols); err != nil {
		return nil, nil
	}
	return symbols, nil
}

// PrepareRename checks if a symbol at a position can be renamed.
func (c *LSPClient) PrepareRename(ctx context.Context, uri string, line, char int) (*Range, error) {
	result, err := c.call(ctx, "textDocument/prepareRename", map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri},
		"position":     map[string]interface{}{"line": line, "character": char},
	})
	if refused := (*ResponseError)(nil); errors.As(err, &refused) {
		return nil, nil // not renamable, or no prepareRename support
	}
	if err != nil {
		return nil, err
	}
	var r Range
	if err := json.Unmarshal(result, &r); err != nil {
		return nil, nil // not renamable
	}
	return &r, nil
}

// MarkupKind values carried by a MarkupContent hover value.
const (
	MarkupKindPlaintext = "plaintext"
	MarkupKindMarkdown  = "markdown"
)

// Hover is the decoded result of a textDocument/hover request.
// Contents is the hover text decoded from whichever legal LSP contents
// shape the server sent (see parseHoverContents); Range is the
// optional hovered range, carried through untouched.
type Hover struct {
	Contents string
	Range    *Range
}

// Hover returns hover information for the symbol at a position. line
// and char are 0-based, char in the negotiated position encoding — the
// same passthrough contract as GotoDefinition/FindReferences: callers
// forward columns in negotiated units and no local conversion is
// applied. A null result (the server has no hover at this position)
// returns (nil, nil), distinct from an error.
func (c *LSPClient) Hover(ctx context.Context, uri string, line, char int) (*Hover, error) {
	result, err := c.call(ctx, "textDocument/hover", map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri},
		"position":     map[string]interface{}{"line": line, "character": char},
	})
	if err != nil {
		return nil, err
	}
	return parseHoverResult(result)
}

// parseHoverResult decodes a textDocument/hover result. A null or
// empty result is a nil hover with no error.
func parseHoverResult(result json.RawMessage) (*Hover, error) {
	trimmed := strings.TrimSpace(string(result))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var wire struct {
		Contents json.RawMessage `json:"contents"`
		Range    *Range          `json:"range,omitempty"`
	}
	if err := json.Unmarshal(result, &wire); err != nil {
		return nil, fmt.Errorf("lsp: parse hover result: %w", err)
	}
	text, err := parseHoverContents(wire.Contents)
	if err != nil {
		return nil, err
	}
	return &Hover{Contents: text, Range: wire.Range}, nil
}

// parseHoverContents decodes the three legal LSP hover contents shapes:
//   - MarkupContent {kind, value}: value verbatim (markdown/plaintext);
//   - MarkedString {language, value}: fenced code block, unless the
//     value is already fenced (an object carrying only value is
//     returned verbatim);
//   - MarkedString string: verbatim; and MarkedString[]: each element
//     decoded by the rules above, non-empty parts joined with a blank
//     line.
//
// Missing/null contents decode to "". Any other JSON shape is an error
// so callers surface an honest failure instead of inventing text.
func parseHoverContents(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", nil
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", fmt.Errorf("lsp: hover contents string: %w", err)
		}
		return s, nil
	case '[':
		var elems []json.RawMessage
		if err := json.Unmarshal(raw, &elems); err != nil {
			return "", fmt.Errorf("lsp: hover contents array: %w", err)
		}
		parts := make([]string, 0, len(elems))
		for _, elem := range elems {
			text, err := parseHoverContents(elem)
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(text) != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n\n"), nil
	case '{':
		var obj struct {
			Kind     string `json:"kind"`
			Language string `json:"language"`
			Value    string `json:"value"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return "", fmt.Errorf("lsp: hover contents object: %w", err)
		}
		if obj.Language != "" && obj.Kind == "" {
			// MarkedString object: code in a named language.
			if strings.TrimSpace(obj.Value) == "" {
				return "", nil
			}
			if strings.HasPrefix(strings.TrimSpace(obj.Value), "```") {
				return obj.Value, nil
			}
			return "```" + obj.Language + "\n" + obj.Value + "\n```", nil
		}
		// MarkupContent (kind present) or a bare {value} object.
		return obj.Value, nil
	default:
		return "", fmt.Errorf("lsp: hover contents: unsupported JSON shape starting with %q", trimmed[0])
	}
}

// Rename renames a symbol at a position across the workspace.
func (c *LSPClient) Rename(ctx context.Context, uri string, line, char int, newName string) (*WorkspaceEdit, error) {
	result, err := c.call(ctx, "textDocument/rename", map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri},
		"position":     map[string]interface{}{"line": line, "character": char},
		"newName":      newName,
	})
	if err != nil {
		return nil, err
	}
	var edit WorkspaceEdit
	if err := json.Unmarshal(result, &edit); err != nil {
		return nil, nil
	}
	return &edit, nil
}
