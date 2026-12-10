package tool

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/lsp"
)

// fakeLSPServerProcess is a scripted LSP server used by the encoding tests
// below. The test binary re-executes itself as the server subprocess (the
// internal/mcp fixture pattern): env REFLECT_FAKE_LSP_HELPER=1 arms it and
// REFLECT_FAKE_LSP_ENCODING is the positionEncoding it declares in
// `initialize` ("" = declares none, so the client must fall back to the
// spec-default UTF-16 and the fake speaks UTF-16).
//
// The fake is self-validating: prepareRename/rename only succeed when the
// position the client sent lands inside the target symbol *in the fake's
// own encoding*. A client that computes the auto-located column in the
// wrong encoding (e.g. UTF-16 columns sent to a UTF-8 server) gets no
// edits, and a client that applies the returned ranges under the wrong
// encoding splices the astral fixture at wrong byte offsets — both are
// observable as test failures.
func TestFakeLSPServerProcess(t *testing.T) {
	if os.Getenv("REFLECT_FAKE_LSP_HELPER") != "1" {
		return
	}
	declared := os.Getenv("REFLECT_FAKE_LSP_ENCODING")
	eff := lsp.PositionEncodingUTF16
	if declared == string(lsp.PositionEncodingUTF8) {
		eff = lsp.PositionEncodingUTF8
	}
	srv := &fakeEncodingServer{
		declared:   declared,
		enc:        eff,
		hoverShape: os.Getenv("REFLECT_FAKE_LSP_HOVER_SHAPE"),
	}
	srv.run()
	os.Exit(0)
}

type fakeEncodingServer struct {
	declared string
	enc      lsp.PositionEncoding
	docText  string
	docURI   string
	// hoverShape selects the textDocument/hover contents shape the fake
	// returns: ""/"markup" (MarkupContent), "marked" (MarkedString
	// object), "plain" (plain string), "array" (MarkedString[]), or
	// "null" (null result even on a valid position).
	hoverShape string
}

func (s *fakeEncodingServer) run() {
	reader := bufio.NewReader(os.Stdin)
	for {
		body, ok := readLSPFrame(reader)
		if !ok {
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(body, &req) != nil {
			continue
		}
		result, hasResult := s.handle(req.Method, req.Params)
		if len(req.ID) == 0 || !hasResult {
			continue
		}
		resp, err := json.Marshal(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
		if err != nil {
			return
		}
		fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n", len(resp))
		if _, err := os.Stdout.Write(resp); err != nil {
			return
		}
	}
}

func readLSPFrame(reader *bufio.Reader) ([]byte, bool) {
	contentLength := 0
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, false
		}
		if line == "\r\n" || line == "\n" {
			break
		}
		header := strings.TrimSpace(line)
		if strings.HasPrefix(header, "Content-Length:") {
			n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(header, "Content-Length:")))
			if err == nil && n > 0 {
				contentLength = n
			}
		}
	}
	if contentLength == 0 {
		return nil, false
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, false
	}
	return body, true
}

var fakeAlphaRE = regexp.MustCompile(`\balpha\b`)

func (s *fakeEncodingServer) handle(method string, params json.RawMessage) (interface{}, bool) {
	switch method {
	case "initialize":
		caps := map[string]interface{}{}
		if s.declared != "" {
			caps["positionEncoding"] = s.declared
		}
		return map[string]interface{}{
			"capabilities": caps,
			"serverInfo":   map[string]string{"name": "fake-encoding-server", "version": "1"},
		}, true
	case "textDocument/didOpen":
		var p struct {
			TextDocument struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(params, &p) == nil {
			s.docText = p.TextDocument.Text
			s.docURI = p.TextDocument.URI
		}
		return nil, false
	case "textDocument/prepareRename":
		pos, ok := parseFakePosition(params)
		if !ok {
			return nil, true
		}
		if rng, found := s.rangeAtPosition(pos); found {
			return rng, true
		}
		return nil, true
	case "textDocument/rename":
		var p struct {
			Position lsp.Position `json:"position"`
			NewName  string       `json:"newName"`
		}
		if json.Unmarshal(params, &p) != nil {
			return map[string]interface{}{"changes": map[string]interface{}{}}, true
		}
		if _, found := s.rangeAtPosition(p.Position); !found {
			return map[string]interface{}{"changes": map[string]interface{}{}}, true
		}
		edits := make([]lsp.TextEdit, 0)
		for _, occ := range fakeAlphaRE.FindAllStringIndex(s.docText, -1) {
			edits = append(edits, lsp.TextEdit{Range: s.rangeForBytes(occ[0], occ[1]), NewText: p.NewName})
		}
		return map[string]interface{}{
			"changes": map[string][]lsp.TextEdit{s.docURI: edits},
		}, true
	case "textDocument/definition", "textDocument/references":
		// Return every alpha occurrence in the opened document (the
		// MCPLSP delegation tests assert these locations come back;
		// position validation is unnecessary for that proof).
		locs := make([]lsp.Location, 0)
		for _, occ := range fakeAlphaRE.FindAllStringIndex(s.docText, -1) {
			locs = append(locs, lsp.Location{URI: s.docURI, Range: s.rangeForBytes(occ[0], occ[1])})
		}
		return locs, true
	case "textDocument/documentSymbol":
		symbols := make([]lsp.SymbolInformation, 0)
		if occ := fakeAlphaRE.FindStringIndex(s.docText); occ != nil {
			symbols = append(symbols, lsp.SymbolInformation{
				Name:     "alpha",
				Location: lsp.Location{URI: s.docURI, Range: s.rangeForBytes(occ[0], occ[1])},
			})
		}
		return symbols, true
	case "textDocument/hover":
		pos, ok := parseFakePosition(params)
		if !ok {
			return nil, true
		}
		rng, found := s.rangeAtPosition(pos)
		if !found {
			return nil, true // null result: no hover at this position
		}
		switch s.hoverShape {
		case "marked":
			return map[string]interface{}{
				"contents": map[string]interface{}{"language": "go", "value": "func alpha() int"},
				"range":    rng,
			}, true
		case "plain":
			return map[string]interface{}{"contents": "plain alpha hover"}, true
		case "array":
			return map[string]interface{}{
				"contents": []interface{}{
					"first part",
					map[string]interface{}{"language": "go", "value": "func alpha() int"},
					map[string]interface{}{"kind": "plaintext", "value": "third part"},
				},
			}, true
		case "null":
			return nil, true
		default: // "markup" (and unset)
			return map[string]interface{}{
				"contents": map[string]interface{}{"kind": "markdown", "value": "**alpha** documentation"},
				"range":    rng,
			}, true
		}
	case "textDocument/diagnostic":
		items := []interface{}{}
		if occ := fakeAlphaRE.FindStringIndex(s.docText); occ != nil {
			items = append(items, map[string]interface{}{
				"range":    s.rangeForBytes(occ[0], occ[1]),
				"severity": 1,
				"source":   "fake",
				"message":  "fake diagnostic",
			})
		}
		return map[string]interface{}{"items": items}, true
	default:
		return nil, true
	}
}

func parseFakePosition(params json.RawMessage) (lsp.Position, bool) {
	var p struct {
		Position lsp.Position `json:"position"`
	}
	if json.Unmarshal(params, &p) != nil {
		return lsp.Position{}, false
	}
	return p.Position, true
}

// rangeAtPosition returns the target symbol's range when pos (expressed in
// the fake's encoding) lands inside an occurrence of it.
func (s *fakeEncodingServer) rangeAtPosition(pos lsp.Position) (lsp.Range, bool) {
	abs, err := s.byteOffsetForPosition(pos)
	if err != nil {
		return lsp.Range{}, false
	}
	for _, occ := range fakeAlphaRE.FindAllStringIndex(s.docText, -1) {
		if abs >= occ[0] && abs < occ[1] {
			return s.rangeForBytes(occ[0], occ[1]), true
		}
	}
	return lsp.Range{}, false
}

func (s *fakeEncodingServer) byteOffsetForPosition(pos lsp.Position) (int, error) {
	lines := strings.Split(s.docText, "\n")
	if pos.Line < 0 || pos.Line >= len(lines) {
		return 0, fmt.Errorf("line out of range")
	}
	colOff, err := lsp.ColumnToByteOffset(lines[pos.Line], pos.Character, s.enc)
	if err != nil {
		return 0, err
	}
	abs := colOff
	for i := 0; i < pos.Line; i++ {
		abs += len(lines[i]) + 1
	}
	return abs, nil
}

func (s *fakeEncodingServer) positionForByte(abs int) lsp.Position {
	line := strings.Count(s.docText[:abs], "\n")
	lineStart := strings.LastIndex(s.docText[:abs], "\n") + 1
	return lsp.Position{
		Line:      line,
		Character: lsp.EncodedLength(s.docText[lineStart:abs], s.enc),
	}
}

func (s *fakeEncodingServer) rangeForBytes(start, end int) lsp.Range {
	return lsp.Range{Start: s.positionForByte(start), End: s.positionForByte(end)}
}

// fakeEncodingManager builds a manager whose "go" server is the fake above
// declaring the given encoding ("" declares none).
func fakeEncodingManager(t *testing.T, declared string) *lsp.LSPManager {
	t.Helper()
	return fakeEncodingManagerWithEnv(t, declared, nil)
}

// fakeEncodingManagerWithEnv is fakeEncodingManager with extra env for
// the fake server process (e.g. REFLECT_FAKE_LSP_HOVER_SHAPE).
func fakeEncodingManagerWithEnv(t *testing.T, declared string, extra map[string]string) *lsp.LSPManager {
	t.Helper()
	env := map[string]string{
		"REFLECT_FAKE_LSP_HELPER":   "1",
		"REFLECT_FAKE_LSP_ENCODING": declared,
	}
	for k, v := range extra {
		env[k] = v
	}
	mgr := lsp.NewManager(&lsp.LSPConfig{Servers: map[string]lsp.ServerConfig{
		"go": {
			Command:    os.Args[0],
			Args:       []string{"-test.run=^TestFakeLSPServerProcess$"},
			Extensions: []string{".go"},
			Env:        env,
		},
	}})
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

// The astral fixture: "alpha" sits after a 𝄞 on its line, at 1-based
// column 14 in UTF-8 bytes, 12 in UTF-16 units, 11 in runes. It
// discriminates every encoding mix-up in both directions.
const fakeEncodingFixture = "package main\n\nx := \"𝄞\"; alpha = 1\nalpha++\n"
const fakeEncodingRenamed = "package main\n\nx := \"𝄞\"; beta = 1\nbeta++\n"

func TestLSPRenameNegotiatedEncodingFakeServer(t *testing.T) {
	cases := []struct {
		name     string
		declared string
		wantEnc  lsp.PositionEncoding
	}{
		{"server declares utf-8", "utf-8", lsp.PositionEncodingUTF8},
		{"server declares utf-16", "utf-16", lsp.PositionEncodingUTF16},
		{"server declares none (spec default utf-16)", "", lsp.PositionEncodingUTF16},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := fakeEncodingManager(t, tc.declared)
			path := filepath.Join(t.TempDir(), "main.go")
			mustWriteFile(t, path, fakeEncodingFixture)

			// Symbol auto-locate: the column sent to the server must be
			// computed in the negotiated encoding (the fake rejects the
			// rename otherwise), and the returned edits must splice at
			// the right bytes on application.
			input, err := json.Marshal(map[string]interface{}{
				"action": "rename", "path": path, "symbol": "alpha", "new_name": "beta",
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := (LSPTool{Manager: mgr}).Execute(testCtx(), input); err != nil {
				t.Fatalf("rename via fake server (declared %q): %v", tc.declared, err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(data); got != fakeEncodingRenamed {
				t.Errorf("renamed content = %q, want %q", got, fakeEncodingRenamed)
			}
		})
	}
}

func TestLSPRenameOutcomeEncodingFakeServer(t *testing.T) {
	cases := []struct {
		declared string
		wantEnc  lsp.PositionEncoding
	}{
		{"utf-8", lsp.PositionEncodingUTF8},
		{"utf-16", lsp.PositionEncodingUTF16},
		{"", lsp.PositionEncodingUTF16},
	}
	for _, tc := range cases {
		t.Run("declared "+tc.declared, func(t *testing.T) {
			mgr := fakeEncodingManager(t, tc.declared)
			path := filepath.Join(t.TempDir(), "main.go")
			mustWriteFile(t, path, fakeEncodingFixture)
			outcome, err := lspRenameEdits(testCtx(), mgr, path, 0, 0, "alpha", "beta", true)
			if err != nil {
				t.Fatalf("lspRenameEdits (declared %q): %v", tc.declared, err)
			}
			if outcome.Encoding != tc.wantEnc {
				t.Errorf("outcome encoding = %q, want %q (negotiated from declared %q)", outcome.Encoding, tc.wantEnc, tc.declared)
			}
			if outcome.OldName != "alpha" {
				t.Errorf("old name = %q, want alpha (prepare-rename range must decode in the negotiated encoding)", outcome.OldName)
			}
			if outcome.Edits != 2 {
				t.Errorf("edits = %d, want 2", outcome.Edits)
			}
		})
	}
}

func TestLSPRenameExplicitColumnUTF8FakeServer(t *testing.T) {
	// Explicit 1-based column 14 is alpha's byte column: under the
	// negotiated-unit contract a UTF-8 server receives it verbatim and
	// the rename lands. (The UTF-16 column 12 would point at the space
	// before alpha in UTF-8 bytes and the fake would reject it.)
	mgr := fakeEncodingManager(t, "utf-8")
	path := filepath.Join(t.TempDir(), "main.go")
	mustWriteFile(t, path, fakeEncodingFixture)
	input, err := json.Marshal(map[string]interface{}{
		"action": "rename", "path": path, "line": 3, "column": 14, "new_name": "beta",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (LSPTool{Manager: mgr}).Execute(testCtx(), input); err != nil {
		t.Fatalf("explicit-column rename: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != fakeEncodingRenamed {
		t.Errorf("renamed content = %q, want %q", got, fakeEncodingRenamed)
	}
}

func TestLSPDiagnosticsDisplayNegotiatedEncodingFakeServer(t *testing.T) {
	// Displayed columns are the server's negotiated-unit Characters + 1
	// (passthrough contract): alpha is at byte 13 / UTF-16 unit 11
	// (0-based) on line 1 of this fixture. The UTF-8 run additionally
	// labels the unit in the header; UTF-16 (declared or default) output
	// must stay byte-identical to the unsuffixed form.
	cases := []struct {
		declared  string
		want      string
		wantExact string
	}{
		{"utf-8", "fake:1:14", "## Diagnostics (columns in utf-8 bytes)\n\n- fake:1:14 [1] fake diagnostic"},
		{"utf-16", "fake:1:12", "## Diagnostics\n\n- fake:1:12 [1] fake diagnostic"},
		{"", "fake:1:12", "## Diagnostics\n\n- fake:1:12 [1] fake diagnostic"},
	}
	for _, tc := range cases {
		t.Run("declared "+tc.declared, func(t *testing.T) {
			mgr := fakeEncodingManager(t, tc.declared)
			path := filepath.Join(t.TempDir(), "main.go")
			mustWriteFile(t, path, "x := \"𝄞\"; alpha = 1\n")
			input, err := json.Marshal(map[string]interface{}{
				"action": "diagnostics", "path": path,
			})
			if err != nil {
				t.Fatal(err)
			}
			out, err := (LSPTool{Manager: mgr}).Execute(testCtx(), input)
			if err != nil {
				t.Fatalf("diagnostics: %v", err)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("diagnostics output = %q, want it to contain %q", out, tc.want)
			}
			if out != tc.wantExact {
				t.Errorf("diagnostics output = %q, want exactly %q", out, tc.wantExact)
			}
			if tc.declared != "utf-8" && strings.Contains(out, "(columns in utf-8 bytes)") {
				t.Errorf("utf-16/default diagnostics output = %q, must not carry the utf-8 suffix", out)
			}
		})
	}
}

// TestLSPFormatServerColumnUnitLabel: the three passthrough display helpers
// suffix their header with the column unit only for a UTF-8 negotiated
// encoding; UTF-16, the empty (spec-default) encoding, and UTF-32 output
// are byte-identical to the unsuffixed form, and empty results never gain
// a suffix under any encoding.
func TestLSPFormatServerColumnUnitLabel(t *testing.T) {
	const suffix = " (columns in utf-8 bytes)"
	diagnostics := []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 13}},
		Severity: 1, Source: "fake", Message: "boom",
	}}
	locations := []lsp.Location{{
		URI:   "file:///tmp/x.go",
		Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 4}},
	}}
	symbols := []lsp.SymbolInformation{{
		Name:     "alpha",
		Location: lsp.Location{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 0}}},
	}}

	plainDiag := "## Diagnostics\n\n- fake:1:14 [1] boom"
	utf8Diag := "## Diagnostics" + suffix + "\n\n- fake:1:14 [1] boom"
	plainLoc := "## Definitions\n\n- /tmp/x.go:3:5"
	utf8Loc := "## Definitions" + suffix + "\n\n- /tmp/x.go:3:5"
	plainSym := "## Symbols\n\n- alpha at 2:1"
	utf8Sym := "## Symbols" + suffix + "\n\n- alpha at 2:1"

	cases := []struct {
		name     string
		enc      lsp.PositionEncoding
		wantDiag string
		wantLoc  string
		wantSym  string
	}{
		{"utf-8", lsp.PositionEncodingUTF8, utf8Diag, utf8Loc, utf8Sym},
		{"UTF-8 case-insensitive", lsp.PositionEncoding("UTF-8"), utf8Diag, utf8Loc, utf8Sym},
		{"utf-16", lsp.PositionEncodingUTF16, plainDiag, plainLoc, plainSym},
		{"empty is utf-16 default", "", plainDiag, plainLoc, plainSym},
		{"utf-32", lsp.PositionEncodingUTF32, plainDiag, plainLoc, plainSym},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatServerDiagnostics(diagnostics, tc.enc); got != tc.wantDiag {
				t.Errorf("diagnostics = %q, want %q", got, tc.wantDiag)
			}
			if got := formatServerLocations("Definitions", locations, tc.enc); got != tc.wantLoc {
				t.Errorf("locations = %q, want %q", got, tc.wantLoc)
			}
			if got := formatServerSymbols(symbols, tc.enc); got != tc.wantSym {
				t.Errorf("symbols = %q, want %q", got, tc.wantSym)
			}
		})
	}

	// Empty results carry no columns: identical under every encoding.
	for _, enc := range []lsp.PositionEncoding{lsp.PositionEncodingUTF8, lsp.PositionEncodingUTF16, ""} {
		if got := formatServerDiagnostics(nil, enc); got != "No diagnostics found." {
			t.Errorf("empty diagnostics (enc %q) = %q, want unchanged", enc, got)
		}
		if got := formatServerLocations("Definitions", nil, enc); got != "No definitions found." {
			t.Errorf("empty locations (enc %q) = %q, want unchanged", enc, got)
		}
		if got := formatServerSymbols(nil, enc); got != "No symbols found." {
			t.Errorf("empty symbols (enc %q) = %q, want unchanged", enc, got)
		}
	}

	// The input column schema states the display-suffix contract.
	desc := (LSPTool{}).Schema().Properties["column"].Description
	if !strings.Contains(desc, "(columns in utf-8 bytes)") {
		t.Errorf("column schema description = %q, want it to mention the utf-8 display suffix", desc)
	}
}
