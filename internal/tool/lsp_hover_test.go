package tool

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/lsp"
)

// hoverShapeManager builds a fake-server manager whose hover handler
// returns the given contents shape ("" = MarkupContent).
func hoverShapeManager(t *testing.T, shape string) *lsp.LSPManager {
	t.Helper()
	return fakeEncodingManagerWithEnv(t, "", map[string]string{
		"REFLECT_FAKE_LSP_HOVER_SHAPE": shape,
	})
}

func lspHoverExecute(t *testing.T, tool LSPTool, path string, line, column int) string {
	t.Helper()
	input, err := json.Marshal(map[string]interface{}{
		"action": "hover", "path": path, "line": line, "column": column,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Execute(testCtx(), input)
	if err != nil {
		t.Fatalf("hover: %v", err)
	}
	return out
}

// Every legal LSP contents shape comes back through the tool layer as
// exactly its decoded hover text.
func TestLSPHoverFakeServerShapes(t *testing.T) {
	cases := []struct {
		name  string
		shape string
		want  string
	}{
		{"markup content", "markup", "**alpha** documentation"},
		{"markedstring object fenced", "marked", "```go\nfunc alpha() int\n```"},
		{"plain string", "plain", "plain alpha hover"},
		{"markedstring array joined", "array", "first part\n\n```go\nfunc alpha() int\n```\n\nthird part"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := hoverShapeManager(t, tc.shape)
			path := filepath.Join(t.TempDir(), "main.go")
			mustWriteFile(t, path, mcpLSPFixture)

			got := lspHoverExecute(t, LSPTool{Manager: mgr}, path, 3, 1)
			if got != tc.want {
				t.Errorf("hover (%s) = %q, want exactly %q", tc.shape, got, tc.want)
			}
		})
	}
}

// A null hover result (no hover at the position, or the server has no
// hover there at all) is an honest "No hover found.", not an error and
// not the no-server fallback.
func TestLSPHoverNullResult(t *testing.T) {
	t.Run("position outside symbol", func(t *testing.T) {
		mgr := hoverShapeManager(t, "markup")
		path := filepath.Join(t.TempDir(), "main.go")
		mustWriteFile(t, path, mcpLSPFixture)
		if got := lspHoverExecute(t, LSPTool{Manager: mgr}, path, 1, 1); got != "No hover found." {
			t.Errorf("hover on package keyword = %q, want No hover found.", got)
		}
	})
	t.Run("explicit null shape on symbol", func(t *testing.T) {
		mgr := hoverShapeManager(t, "null")
		path := filepath.Join(t.TempDir(), "main.go")
		mustWriteFile(t, path, mcpLSPFixture)
		if got := lspHoverExecute(t, LSPTool{Manager: mgr}, path, 3, 1); got != "No hover found." {
			t.Errorf("null-shape hover = %q, want No hover found.", got)
		}
	})
}

// Positions are forwarded in the negotiated encoding (improve5-c
// passthrough): under a UTF-8-negotiating server the explicit UTF-8
// byte column of alpha lands on the symbol, and the UTF-16 column —
// which points at a different character in UTF-8 units — does not.
func TestLSPHoverUTF8PositionFakeServer(t *testing.T) {
	mgr := fakeEncodingManager(t, "utf-8")
	path := filepath.Join(t.TempDir(), "main.go")
	mustWriteFile(t, path, fakeEncodingFixture)

	if got := lspHoverExecute(t, LSPTool{Manager: mgr}, path, 3, 14); got != "**alpha** documentation" {
		t.Errorf("utf-8 byte-column hover = %q, want alpha hover via negotiated passthrough", got)
	}
	if got := lspHoverExecute(t, LSPTool{Manager: mgr}, path, 3, 12); got != "No hover found." {
		t.Errorf("utf-16-column hover under utf-8 server = %q, want No hover found. (columns are negotiated units, never locally converted)", got)
	}
}

// Without a language server that handles the file, hover has no
// codegraph/linter fallback: both tools surface the honest
// requires-a-configured-server error with no result text.
func TestLSPHoverNoServerHonestError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.go")
	mustWriteFile(t, path, mcpLSPFixture)
	input, err := json.Marshal(map[string]interface{}{
		"action": "hover", "path": path, "line": 3, "column": 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	emptyMgr := lsp.NewManager(&lsp.LSPConfig{Servers: map[string]lsp.ServerConfig{}})
	defer func() { _ = emptyMgr.Close() }()

	cases := []struct {
		name string
		run  func() (string, error)
	}{
		{"lsp no manager", func() (string, error) { return LSPTool{}.Execute(testCtx(), input) }},
		{"lsp manager without server for file", func() (string, error) {
			return LSPTool{Manager: emptyMgr}.Execute(testCtx(), input)
		}},
		{"mcplsp no manager", func() (string, error) {
			return MCPLanguageServerTool{}.Execute(testCtx(), mcpLSPInput(t, map[string]interface{}{
				"action": "hover", "file": path, "line": 3, "column": 1,
			}))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tc.run()
			if out != "" {
				t.Fatalf("unbacked hover must return no result, got %q", out)
			}
			if err == nil || !strings.Contains(err.Error(), "hover requires a configured language server") {
				t.Fatalf("unbacked hover error = %v, want the missing-server gap named (not unknown action, not fake text)", err)
			}
		})
	}
}

func TestFormatHover(t *testing.T) {
	if got := formatHover(nil); got != "No hover found." {
		t.Errorf("formatHover(nil) = %q, want No hover found.", got)
	}
	if got := formatHover(&lsp.Hover{}); got != "No hover found." {
		t.Errorf("formatHover(empty) = %q, want No hover found.", got)
	}
	if got := formatHover(&lsp.Hover{Contents: "  \n"}); got != "No hover found." {
		t.Errorf("formatHover(whitespace) = %q, want No hover found.", got)
	}
	if got := formatHover(&lsp.Hover{Contents: "**alpha** docs"}); got != "**alpha** docs" {
		t.Errorf("formatHover(text) = %q, want the contents text verbatim", got)
	}
}
