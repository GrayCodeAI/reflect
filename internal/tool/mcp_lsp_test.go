package tool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mcpLSPFixture is ASCII-only so line/column expectations are
// encoding-independent: alpha occurs at 3:1 and 4:1.
const mcpLSPFixture = "package main\n\nalpha = 1\nalpha++\n"

func mcpLSPInput(t *testing.T, fields map[string]interface{}) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// assertNoAdviceText pins the improve7-batch-a honesty contract: no MCPLSP
// result may be one of the old stub's advice strings.
func assertNoAdviceText(t *testing.T, out string) {
	t.Helper()
	for _, advice := range []string{
		"Use CodeGraph search",
		"Use CodeGraph trace",
		"Use CodeGraph callers",
		"Use CodeGraph impact",
		"Use CodeGraph node",
		"Use CodeGraph files",
		"codegraph search",
		"codegraph trace",
		"codegraph callers",
		"codegraph impact",
		"codegraph node",
		"codegraph files",
		"`go vet ./...` and `golangci-lint run`",
		"Run: `",
		"Looking up definition",
		"Rename Preview\n\nRename `",
	} {
		if strings.Contains(out, advice) {
			t.Fatalf("MCPLSP result contains stub advice %q:\n%s", advice, out)
		}
	}
}

func TestMCPLSPDelegatesToLSPBackend(t *testing.T) {
	mgr := fakeEncodingManager(t, "")
	tool := MCPLanguageServerTool{Manager: mgr}
	path := filepath.Join(t.TempDir(), "main.go")
	mustWriteFile(t, path, mcpLSPFixture)

	cases := []struct {
		name   string
		fields map[string]interface{}
		want   []string
	}{
		{
			name:   "definition",
			fields: map[string]interface{}{"action": "definition", "file": path, "line": 3, "column": 1},
			want:   []string{"## Definitions", path + ":3:1", path + ":4:1"},
		},
		{
			name:   "references",
			fields: map[string]interface{}{"action": "references", "file": path, "line": 3, "column": 1},
			want:   []string{"## References", path + ":3:1", path + ":4:1"},
		},
		{
			name:   "diagnostics",
			fields: map[string]interface{}{"action": "diagnostics", "file": path},
			want:   []string{"## Diagnostics", "fake diagnostic"},
		},
		{
			name:   "symbols",
			fields: map[string]interface{}{"action": "symbols", "file": path},
			want:   []string{"## Symbols", "- alpha at 3:1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tool.Execute(testCtx(), mcpLSPInput(t, tc.fields))
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			assertNoAdviceText(t, out)
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("%s output = %q, want it to contain %q", tc.name, out, want)
				}
			}
		})
	}
}

func TestMCPLSPRenameDelegatesAndApplies(t *testing.T) {
	mgr := fakeEncodingManager(t, "")
	tool := MCPLanguageServerTool{Manager: mgr}
	path := filepath.Join(t.TempDir(), "main.go")
	mustWriteFile(t, path, mcpLSPFixture)

	out, err := tool.Execute(testCtx(), mcpLSPInput(t, map[string]interface{}{
		"action": "rename", "file": path, "symbol": "alpha", "newName": "beta",
	}))
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	assertNoAdviceText(t, out)
	if !strings.Contains(out, "Applied rename to 1 file(s) (2 edit(s))") {
		t.Errorf("rename output = %q, want the applied-workspace-edit summary", out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "package main\n\nbeta = 1\nbeta++\n"
	if got := string(data); got != want {
		t.Errorf("renamed content = %q, want %q (rename must execute, not preview advice)", got, want)
	}
}

// MCPLSP hover delegates to the real textDocument/hover backend (via
// LSPTool.run): the result is the server's hover contents text.
func TestMCPLSPHoverDelegates(t *testing.T) {
	mgr := hoverShapeManager(t, "markup")
	tool := MCPLanguageServerTool{Manager: mgr}
	path := filepath.Join(t.TempDir(), "main.go")
	mustWriteFile(t, path, mcpLSPFixture)

	out, err := tool.Execute(testCtx(), mcpLSPInput(t, map[string]interface{}{
		"action": "hover", "file": path, "line": 3, "column": 1,
	}))
	if err != nil {
		t.Fatalf("hover delegate: %v", err)
	}
	assertNoAdviceText(t, out)
	if out != "**alpha** documentation" {
		t.Errorf("MCPLSP hover = %q, want the hover contents text from the server", out)
	}
}

// Without a backend, MCPLSP hover fails closed with LSPTool's honest
// requires-a-configured-server error (hover has no fallback), never
// advice text and never the old errMCPLSPHoverUnsupported stub.
func TestMCPLSPHoverNoServerHonestError(t *testing.T) {
	tool := MCPLanguageServerTool{} // nil Manager
	out, err := tool.Execute(testCtx(), mcpLSPInput(t, map[string]interface{}{
		"action": "hover", "file": "main.go", "line": 3, "column": 1,
	}))
	if out != "" {
		t.Fatalf("unbacked hover must return no result text, got %q", out)
	}
	if err == nil || !strings.Contains(err.Error(), "hover requires a configured language server") {
		t.Fatalf("unbacked hover error = %v, want the missing-server gap named", err)
	}
}

func TestMCPLSPFailsClosedWithoutBackend(t *testing.T) {
	tool := MCPLanguageServerTool{} // nil Manager, bare catalog value shape

	// Rename cannot fall back to codegraph: the backend names the missing
	// prerequisite instead of returning advice.
	out, err := tool.Execute(testCtx(), mcpLSPInput(t, map[string]interface{}{
		"action": "rename", "file": "main.go", "line": 1, "column": 1, "symbol": "alpha", "newName": "beta",
	}))
	if out != "" {
		t.Fatalf("unbacked rename must return no result, got %q", out)
	}
	if err == nil || !strings.Contains(err.Error(), "no language-server manager") {
		t.Fatalf("unbacked rename error = %v, want the missing-manager prerequisite named", err)
	}

	// Symbols has no codegraph fallback in the backend: honest error, not
	// "unknown action" and not advice.
	out, err = tool.Execute(testCtx(), mcpLSPInput(t, map[string]interface{}{
		"action": "symbols", "file": "main.go",
	}))
	if out != "" {
		t.Fatalf("unbacked symbols must return no result, got %q", out)
	}
	if err == nil || !strings.Contains(err.Error(), "symbols requires a configured language server") {
		t.Fatalf("unbacked symbols error = %v, want the missing-server gap named", err)
	}

	// Unknown actions keep the pre-existing error shape.
	out, err = tool.Execute(testCtx(), mcpLSPInput(t, map[string]interface{}{"action": "bogus"}))
	if out != "" || err == nil || !strings.Contains(err.Error(), "unknown action: bogus") {
		t.Fatalf("unknown action = (%q, %v), want empty + unknown-action error", out, err)
	}
}

func TestMCPLSPIdentityAndSchemaCompat(t *testing.T) {
	var tool MCPLanguageServerTool
	if tool.Name() != "MCPLSP" {
		t.Fatalf("Name() = %q, want MCPLSP (hosts may reference it)", tool.Name())
	}
	if got := strings.Join(tool.Aliases(), ","); got != "mcplsp,lsp-mcp" {
		t.Fatalf("Aliases() = %q, want mcplsp,lsp-mcp", got)
	}
	props := tool.Schema().Properties
	for _, want := range []string{"action", "file", "line", "column", "symbol", "newName", "language"} {
		if _, ok := props[want]; !ok {
			t.Errorf("schema missing legacy property %q", want)
		}
	}
	// newName (camelCase) is the MCPLSP wire spelling hosts already use;
	// delegation maps it to LSP's new_name internally.
	if _, ok := props["new_name"]; ok {
		t.Error("schema must keep the legacy newName spelling, not new_name")
	}
}
