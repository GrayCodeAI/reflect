package evalloop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// NewWorkspaceRegistry exposes only local text file reads and writes for an
// eval trial. Each operation resolves paths beneath the trial directory with
// os.Root, independently of the current directory or session settings.
func NewWorkspaceRegistry(dir string) (*tool.Registry, error) {
	return newWorkspaceRegistry(dir, nil, false)
}

// NewSpecWorkspaceRegistry builds an isolated workspace registry for multi-file
// Spec2Repo and ClarifyCodeBench evaluations, including AskUserQuestion.
func NewSpecWorkspaceRegistry(dir string, harness *TrialHarness) (*tool.Registry, error) {
	return newWorkspaceRegistry(dir, harness, true)
}

func newWorkspaceRegistry(dir string, harness *TrialHarness, includeAskUser bool) (*tool.Registry, error) {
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
	if includeAskUser {
		tools = append(tools, tool.AskUserQuestionTool{})
	}
	return tool.NewRegistry(tools...), nil
}

// allowWorkspaceFileTools grants this trial's confined file and clarification
// tools in headless sessions.
func allowWorkspaceFileTools(sess *engine.Session, registry *tool.Registry) {
	for _, candidate := range registry.PrimaryTools() {
		switch t := candidate.(type) {
		case workspaceFileTool:
			sess.PermSvc().RememberSessionRule(t.Name(), true)
		case tool.AskUserQuestionTool:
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
	cleanPath := filepath.Clean(args.Path)
	if t.write {
		if args.Content == nil {
			return "", fmt.Errorf("content is required")
		}
		if err := ensureRootParentDirs(root, cleanPath); err != nil {
			return "", err
		}
		if err := root.WriteFile(cleanPath, []byte(*args.Content), 0o600); err != nil {
			return "", err
		}
		return "Wrote " + cleanPath, nil
	}
	data, err := root.ReadFile(cleanPath)
	return string(data), err
}

func ensureRootParentDirs(root *os.Root, cleanRel string) error {
	dir := filepath.ToSlash(filepath.Dir(cleanRel))
	if dir == "." || dir == "" {
		return nil
	}
	cur := ""
	for _, seg := range strings.Split(dir, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if cur == "" {
			cur = seg
		} else {
			cur += "/" + seg
		}
		if err := root.Mkdir(cur, 0o750); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return nil
}
