package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// fakeFormatServerProcess is a scripted LSP server for the FormatFile
// encoding regression test. The test binary re-executes itself as the
// server subprocess (the internal/mcp fixture pattern): env
// REFLECT_FAKE_LSP_HELPER=1 arms it and REFLECT_FAKE_LSP_ENCODING is the
// positionEncoding it declares in `initialize` ("" = declares none, so
// the client negotiates the spec-default UTF-16 and the fake speaks
// UTF-16). Its formatting edits replace every `alpha` with `beta`,
// expressed in its declared encoding.
func TestFakeFormatServerProcess(t *testing.T) {
	if os.Getenv("REFLECT_FAKE_LSP_HELPER") != "1" {
		return
	}
	declared := os.Getenv("REFLECT_FAKE_LSP_ENCODING")
	eff := PositionEncodingUTF16
	if declared == string(PositionEncodingUTF8) {
		eff = PositionEncodingUTF8
	}
	srv := &fakeFormatServer{declared: declared, enc: eff}
	srv.run()
	os.Exit(0)
}

type fakeFormatServer struct {
	declared string
	enc      PositionEncoding
	docText  string
}

var fakeFormatAlphaRE = regexp.MustCompile(`\balpha\b`)

func (s *fakeFormatServer) run() {
	reader := bufio.NewReader(os.Stdin)
	for {
		body, ok := readFakeFormatFrame(reader)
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
			"id":      json.RawMessage(req.ID),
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

func readFakeFormatFrame(reader *bufio.Reader) ([]byte, bool) {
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

func (s *fakeFormatServer) handle(method string, params json.RawMessage) (interface{}, bool) {
	switch method {
	case "initialize":
		caps := map[string]interface{}{}
		if s.declared != "" {
			caps["positionEncoding"] = s.declared
		}
		return map[string]interface{}{
			"capabilities": caps,
			"serverInfo":   map[string]string{"name": "fake-format-server", "version": "1"},
		}, true
	case "textDocument/didOpen":
		var p struct {
			TextDocument struct {
				Text string `json:"text"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(params, &p) == nil {
			s.docText = p.TextDocument.Text
		}
		return nil, false
	case "textDocument/formatting":
		edits := make([]TextEdit, 0)
		for _, occ := range fakeFormatAlphaRE.FindAllStringIndex(s.docText, -1) {
			edits = append(edits, TextEdit{Range: s.rangeForBytes(occ[0], occ[1]), NewText: "beta"})
		}
		return edits, true
	default:
		return nil, true
	}
}

func (s *fakeFormatServer) positionForByte(abs int) Position {
	line := strings.Count(s.docText[:abs], "\n")
	lineStart := strings.LastIndex(s.docText[:abs], "\n") + 1
	return Position{
		Line:      line,
		Character: EncodedLength(s.docText[lineStart:abs], s.enc),
	}
}

func (s *fakeFormatServer) rangeForBytes(start, end int) Range {
	return Range{Start: s.positionForByte(start), End: s.positionForByte(end)}
}

func fakeFormatManager(t *testing.T, declared string) *LSPManager {
	t.Helper()
	mgr := NewManager(&LSPConfig{Servers: map[string]ServerConfig{
		"go": {
			Command:    os.Args[0],
			Args:       []string{"-test.run=^TestFakeFormatServerProcess$"},
			Extensions: []string{".go"},
			Env: map[string]string{
				"REFLECT_FAKE_LSP_HELPER":   "1",
				"REFLECT_FAKE_LSP_ENCODING": declared,
			},
		},
	}})
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

// TestFormatFileNegotiatedEncodingFakeServer is the format-path regression
// test: FormatFile must apply the server's edits in the negotiated
// encoding. The fixture puts `alpha` after an astral character, so a
// UTF-8 edit applied as UTF-16 (or vice versa) splices mid-symbol.
func TestFormatFileNegotiatedEncodingFakeServer(t *testing.T) {
	cases := []struct {
		name     string
		declared string
	}{
		{"server declares utf-8", "utf-8"},
		{"server declares utf-16", "utf-16"},
		{"server declares none (spec default utf-16)", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := fakeFormatManager(t, tc.declared)
			path := filepath.Join(t.TempDir(), "main.go")
			content := "package main\n\nx := \"𝄞\"; alpha = 1\n"
			want := "package main\n\nx := \"𝄞\"; beta = 1\n"
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			changed, err := mgr.FormatFile(context.Background(), path)
			if err != nil {
				t.Fatalf("FormatFile (declared %q): %v", tc.declared, err)
			}
			if !changed {
				t.Fatalf("FormatFile (declared %q) reported no change", tc.declared)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(data); got != want {
				t.Errorf("formatted content = %q, want %q", got, want)
			}
		})
	}
}
