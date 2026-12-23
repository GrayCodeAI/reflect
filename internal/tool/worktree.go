package tool

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/gitcmd"
)

// EnterWorktreeTool switches to a git worktree.
type EnterWorktreeTool struct{}

// EnterWorktreeInput is the typed input for EnterWorktreeTool.
type EnterWorktreeInput struct {
	Path   string `json:"path"`
	Branch string `json:"branch,omitempty"`
}

func (EnterWorktreeTool) Name() string      { return "EnterWorktree" }
func (EnterWorktreeTool) Aliases() []string { return nil }
func (EnterWorktreeTool) Description() string {
	return "Switch to a git worktree directory."
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (EnterWorktreeTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"path":   {Type: "string", Description: "Path to the worktree directory"},
			"branch": {Type: "string", Description: "Branch to create/checkout (optional, creates worktree if path doesn't exist)"},
		},
		Required: []string{"path"},
	}
}

func (EnterWorktreeTool) Parameters() map[string]interface{} {
	return enterWorktreeSchema.ToJSONSchema()
}

// enterWorktreeSchema is the single source of truth for EnterWorktree's input schema.
var enterWorktreeSchema = EnterWorktreeTool{}.Schema()

func (EnterWorktreeTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[EnterWorktreeInput]("EnterWorktree", input)
	if err != nil {
		return "", err
	}
	if p.Path == "" {
		return "", fmt.Errorf("path is required")
	}

	from, err := workspaceDir(ctx)
	if err != nil {
		return "", err
	}
	path, err := filepath.Abs(resolveToolPath(ctx, p.Path))
	if err != nil {
		return "", err
	}

	if _, err := os.Stat(path); os.IsNotExist(err) {
		branch := cmp.Or(p.Branch, filepath.Base(path))
		if out, err := gitIn(ctx, from, "worktree", "add", path, "-b", branch); err != nil {
			return "", fmt.Errorf("failed to create worktree: %s", out)
		}
		// Symlink shared directories to avoid disk bloat
		symlinkSharedDirs(ctx, from, path)
	} else if err := isWorktreeOf(ctx, from, path); err != nil {
		return "", err
	}

	if err := changeWorkspace(ctx, path); err != nil {
		return "", fmt.Errorf("failed to change to worktree: %w", err)
	}
	branch, _ := gitIn(ctx, path, "rev-parse", "--abbrev-ref", "HEAD")
	return fmt.Sprintf("Switched to worktree: %s (branch: %s)", path, branch), nil
}

// gitIn runs git in dir and returns what it prints.
func gitIn(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitcmd.Command(ctx, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// isWorktreeOf returns an error unless path is a worktree of the repository
// that from belongs to, besides its main one. The session may change files in
// the folder it is in, so another repository would be a way around the limits.
func isWorktreeOf(ctx context.Context, from, path string) error {
	dirs := func(dir string) (own, common string, err error) {
		out, err := gitIn(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
		own, common, _ = strings.Cut(out, "\n")
		if err != nil {
			err = fmt.Errorf("not a valid git repository: %s: %s", dir, out)
		}
		return own, common, err
	}
	_, repo, err := dirs(from)
	if err != nil {
		return err
	}
	own, common, err := dirs(path)
	switch {
	case err != nil:
		return err
	case common != repo:
		return fmt.Errorf("%s belongs to another repository", path)
	case own == common:
		return fmt.Errorf("%s appears to be the main repository, not a worktree", path)
	}
	return nil
}

// changeWorkspace makes dir the folder that the session works in.
func changeWorkspace(ctx context.Context, dir string) error {
	if tc := GetToolContext(ctx); tc != nil && tc.WorkingDir != "" {
		if tc.SetWorkingDir == nil {
			return fmt.Errorf("this session can't change its folder")
		}
		tc.SetWorkingDir(dir)
		return nil
	}
	return os.Chdir(dir)
}

// ExitWorktreeTool returns to the main repository from a worktree.
type ExitWorktreeTool struct{}

// ExitWorktreeInput is the typed input for ExitWorktreeTool.
type ExitWorktreeInput struct {
	Cleanup bool `json:"cleanup,omitempty"`
}

func (ExitWorktreeTool) Name() string      { return "ExitWorktree" }
func (ExitWorktreeTool) Aliases() []string { return nil }
func (ExitWorktreeTool) Description() string {
	return "Return to the main repository from a git worktree."
}

// Schema returns the typed input schema. Parameters() delegates to it so the
// two cannot diverge.
func (ExitWorktreeTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"cleanup": {Type: "boolean", Description: "Remove the worktree after exiting (default: false)"},
		},
	}
}

func (ExitWorktreeTool) Parameters() map[string]interface{} {
	return exitWorktreeSchema.ToJSONSchema()
}

// exitWorktreeSchema is the single source of truth for ExitWorktree's input schema.
var exitWorktreeSchema = ExitWorktreeTool{}.Schema()

func (ExitWorktreeTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[ExitWorktreeInput]("ExitWorktree", input)
	if err != nil {
		return "", err
	}

	from, err := workspaceDir(ctx)
	if err != nil {
		return "", err
	}
	current, err := gitIn(ctx, from, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("not in a git repository: %s", current)
	}
	list, err := gitIn(ctx, from, "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("failed to list worktrees: %s", list)
	}
	// The first one is the main one.
	first, _, _ := strings.Cut(list, "\n")
	main, ok := strings.CutPrefix(first, "worktree ")
	if !ok {
		return "", fmt.Errorf("could not find main worktree")
	}
	if current == main {
		return "Already in main repository: " + main, nil
	}

	if err := changeWorkspace(ctx, main); err != nil {
		return "", fmt.Errorf("failed to change to main repository: %w", err)
	}
	message := "Returned to main repository: " + main
	if p.Cleanup {
		if out, err := gitIn(ctx, main, "worktree", "remove", current); err != nil {
			message += "\nWarning: failed to remove worktree: " + out
		} else {
			message += "\nWorktree removed: " + current
		}
	}
	return message, nil
}

// symlinkSharedDirs creates symlinks for common directories to avoid disk bloat
// when multiple worktrees are created.
func symlinkSharedDirs(ctx context.Context, from, worktree string) {
	repo, err := gitIn(ctx, from, "rev-parse", "--show-toplevel")
	if err != nil {
		return
	}
	for _, dir := range []string{"node_modules", ".cache", ".next", "dist", "build"} {
		if _, err := os.Stat(filepath.Join(repo, dir)); err == nil {
			// It fails if the worktree has the folder already.
			_ = os.Symlink(filepath.Join(repo, dir), filepath.Join(worktree, dir))
		}
	}
}
