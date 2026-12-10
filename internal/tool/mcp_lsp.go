package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/GrayCodeAI/reflect/internal/lsp"
)

// MCPLanguageServerTool provides deep code understanding via MCP language server.
// Based on isaacphi/mcp-language-server - wraps LSP capabilities as MCP tools.
// This gives reflect go-to-definition, find-references, and rename capabilities
// across multiple languages without running a language server directly.
//
// Execution delegates to the in-package LSPTool backend (see the mapping in
// Execute): the language server configured for a file when one exists, else
// LSPTool's codegraph/linter fallbacks. It never returns advice text in place
// of a result. The one exception is hover: internal/lsp has no
// textDocument/hover client method, so hover fails with
// errMCPLSPHoverUnsupported instead of pretending to answer.
type MCPLanguageServerTool struct {
	Manager *lsp.LSPManager
}

// errMCPLSPHoverUnsupported names the hover gap honestly: there is no hover
// backend anywhere in the local LSP stack to delegate to.
var errMCPLSPHoverUnsupported = errors.New("MCPLSP hover is not supported: the local LSP client (internal/lsp) implements no textDocument/hover request — no hover backend is available")

// MCPLanguageServerInput is the typed input for MCPLanguageServerTool.
type MCPLanguageServerInput struct {
	Action   string `json:"action"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Symbol   string `json:"symbol"`
	NewName  string `json:"newName"`
	Language string `json:"language"`
}

func (MCPLanguageServerTool) Name() string      { return "MCPLSP" }
func (MCPLanguageServerTool) Aliases() []string { return []string{"mcplsp", "lsp-mcp"} }
func (MCPLanguageServerTool) Description() string {
	return "Deep code understanding via the built-in LSP backend. Provides go-to-definition, find-references, rename, and diagnostics across multiple languages."
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (MCPLanguageServerTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"action":   {Type: "string", Enum: []interface{}{"definition", "references", "rename", "diagnostics", "hover", "symbols"}, Description: "LSP action to perform"},
			"file":     {Type: "string", Description: "File path"},
			"line":     {Type: "integer", Description: "Line number (1-based)"},
			"column":   {Type: "integer", Description: "Column number (1-based)"},
			"symbol":   {Type: "string", Description: "Symbol name (for rename: old name)"},
			"newName":  {Type: "string", Description: "New name for rename action"},
			"language": {Type: "string", Description: "Language server to use (go, python, typescript, rust)"},
		},
		Required: []string{"action"},
	}
}

func (MCPLanguageServerTool) Parameters() map[string]interface{} {
	return mcpLSPLanguageSchema.ToJSONSchema()
}

// mcpLSPLanguageSchema is the single source of truth for MCPLanguageServer's input schema.
var mcpLSPLanguageSchema = MCPLanguageServerTool{}.Schema()

// Execute maps MCPLSP's wire fields onto LSPInput and delegates to the real
// LSPTool backend (LSPTool.run):
//
//	definition  -> definition  (file→path; language server, else codegraph)
//	references  -> references  (file→path; language server, else codegraph)
//	rename      -> rename      (file→path, newName→new_name; language-server
//	                            workspace edit, errors naming the prerequisite
//	                            when no manager/server is available)
//	diagnostics -> diagnostics (file→path; language server, else the local
//	                            linter for the file extension — the legacy
//	                            `language` field is kept for schema compat and
//	                            ignored, the backend keys off the file)
//	symbols     -> symbols     (file→path; DocumentSymbol via the language
//	                            server, honest error when none handles the file)
//	hover       -> errMCPLSPHoverUnsupported (no hover backend exists)
func (t MCPLanguageServerTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[MCPLanguageServerInput]("MCPLanguageServer", input)
	if err != nil {
		return "", err
	}

	switch p.Action {
	case "definition", "references", "rename", "diagnostics", "symbols":
		return (LSPTool{Manager: t.Manager}).run(ctx, LSPInput{
			Action:  p.Action,
			Path:    p.File,
			Line:    p.Line,
			Column:  p.Column,
			Symbol:  p.Symbol,
			NewName: p.NewName,
		})
	case "hover":
		return "", errMCPLSPHoverUnsupported
	default:
		return "", fmt.Errorf("unknown action: %s", p.Action)
	}
}
