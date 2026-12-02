package evalloop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// NewWorkspaceRegistry exposes only local text file reads and writes for an
// eval trial. Each operation resolves paths beneath the trial directory with
// os.Root, independently of the current directory or session settings.
func NewWorkspaceRegistry(dir string) (*tool.Registry, error) {
	return newWorkspaceRegistry(dir, nil)
}

func newWorkspaceRegistry(dir string, harness *TrialHarness) (*tool.Registry, error) {
	if dir == "" {
		return nil, fmt.Errorf("eval workspace directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("eval workspace %q must be a directory", dir)
	}
	var tools []tool.Tool
	if harness.fileToolEnabled("tool.Read") {
		tools = append(tools, workspaceFileTool{dir: abs})
	}
	if harness.fileToolEnabled("tool.Write") {
		tools = append(tools, workspaceFileTool{dir: abs, write: true})
	}
	return tool.NewRegistry(tools...), nil
}

// allowWorkspaceFileTools grants this trial's confined file operations in
// headless sessions. Check the concrete implementation before granting it.
func allowWorkspaceFileTools(sess *engine.Session, registry *tool.Registry) {
	for _, candidate := range registry.PrimaryTools() {
		if t, ok := candidate.(workspaceFileTool); ok {
			sess.PermSvc().RememberSessionRule(t.Name(), true)
		}
	}
}

type workspaceFileTool struct {
	dir   string
	write bool
}

func (t workspaceFileTool) Name() string {
	if t.write {
		return "write_file"
	}
	return "read_file"
}

func (t workspaceFileTool) Description() string {
	if t.write {
		return "Create or replace a text file in the task workspace."
	}
	return "Read the text of a file in the task workspace."
}

func (t workspaceFileTool) Schema() tool.ToolSchema {
	s := tool.ToolSchema{
		Type: "object",
		Properties: map[string]tool.SchemaProperty{
			"path": {Type: "string", Description: "Relative path within the task workspace."},
		},
		Required: []string{"path"},
	}
	if t.write {
		s.Properties["content"] = tool.SchemaProperty{Type: "string", Description: "Complete new file contents."}
		s.Required = append(s.Required, "content")
	}
	return s
}

func (t workspaceFileTool) Parameters() map[string]interface{} {
	return t.Schema().ToJSONSchema()
}

func (t workspaceFileTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	args, err := tool.DecodeInput[struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
	}](t.Name(), input)
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(args.Path) || filepath.Clean(args.Path) == "." {
		return "", fmt.Errorf("path must name a file within the task workspace")
	}
	root, err := os.OpenRoot(t.dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if t.write {
		if args.Content == nil {
			return "", fmt.Errorf("content is required")
		}
		if err := root.WriteFile(args.Path, []byte(*args.Content), 0o600); err != nil {
			return "", err
		}
		return "Wrote " + args.Path, nil
	}
	data, err := root.ReadFile(args.Path)
	return string(data), err
}
