package tool

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// resolveToolPath interprets relative paths in the session's workspace without
// changing the process-wide cwd, which other concurrent sessions may be using.
func resolveToolPath(ctx context.Context, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	if tc := GetToolContext(ctx); tc != nil && tc.WorkingDir != "" {
		resolved := filepath.Join(tc.WorkingDir, path)
		if abs, err := filepath.Abs(resolved); err == nil {
			return abs
		}
		return resolved
	}
	return path
}

// workspaceDir returns the folder that a session works in. A tool must not take
// the folder of the process instead: one process can have several sessions, each
// in its own folder, such as sub-agents in worktrees.
func workspaceDir(ctx context.Context) (string, error) {
	if tc := GetToolContext(ctx); tc != nil && tc.WorkingDir != "" {
		return tc.WorkingDir, nil
	}
	return os.Getwd()
}

// workspacePath checks a path that a tool is to work in or on and returns it
// absolute if the session has a folder. Without a path it is that folder.
func workspacePath(ctx context.Context, path string) (string, error) {
	path = resolveToolPath(ctx, cmp.Or(path, "."))
	return path, validatePathAllowed(ctx, path)
}

// filePath is workspacePath for a file whose content a tool uses.
func filePath(ctx context.Context, path string) (string, error) {
	path, err := workspacePath(ctx, path)
	if err != nil {
		return "", err
	}
	if reason := IsSensitivePath(path); reason != "" {
		return "", fmt.Errorf("blocked: %s", reason)
	}
	return path, nil
}

// editPath is filePath for a file that a tool changes.
func editPath(ctx context.Context, path string) (string, error) {
	path, err := filePath(ctx, path)
	if err != nil {
		return "", err
	}
	if tc := GetToolContext(ctx); tc != nil && tc.Protected != nil {
		real, err := guardedAbs(path)
		if err != nil {
			return "", err
		}
		if tc.Protected.IsProtected(path) || tc.Protected.IsProtected(real) {
			return "", fmt.Errorf("path %s is protected (read-only)", path)
		}
	}
	return path, nil
}

// WorkspaceArguments returns a copy with built-in file-tool paths rooted in
// workingDir. The host calls this before permission checks so the approved
// paths and the paths used by execution are identical. Remote tool arguments
// are left alone because they may refer to another machine's filesystem.
func WorkspaceArguments(name string, args map[string]interface{}, workingDir string) map[string]interface{} {
	if workingDir == "" {
		return args
	}
	if abs, err := filepath.Abs(workingDir); err == nil {
		workingDir = abs
	}
	switch name {
	case "Read", "Write", "Edit", "StructuredEdit", "MultiEdit", "StrReplaceEditor", "LS", "Glob", "Grep", "Download", "Outline", "Refactor", "SmartCreate",
		"NotebookEdit", "OrganizeImports", "ResolveConflicts", "SmartRead", "Diagnostics", "EnterWorktree":
	default:
		return args
	}
	copyArgs := make(map[string]interface{}, len(args))
	for key, value := range args {
		copyArgs[key] = value
		switch key {
		case "path", "file_path", "file", "destination":
			if path, ok := value.(string); ok && path != "" && !filepath.IsAbs(path) {
				copyArgs[key] = filepath.Join(workingDir, path)
			}
		}
	}
	return copyArgs
}

func validatePathAllowed(ctx context.Context, path string) error {
	tc := GetToolContext(ctx)
	if tc == nil {
		// Fail closed: a model-facing file tool invoked without a ToolContext
		// has no allowed-directory policy to enforce. Internal callers that
		// legitimately operate without one use the pinned helpers below, which
		// pin the parent directory with os.Root but skip this check.
		return fmt.Errorf("path access denied: no tool context attached for %q", path)
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("path is required")
	}
	absPath, err := guardedAbs(resolveToolPath(ctx, path))
	if err != nil {
		return err
	}
	roots := append([]string{resolveToolPath(ctx, ".")}, tc.AllowedDirectories...)
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absRoot, err := guardedAbs(resolveToolPath(ctx, root))
		if err != nil {
			continue
		}
		if sameOrWithin(absPath, absRoot) {
			return nil
		}
	}
	return fmt.Errorf("path %s is outside the working directory and allowed directories; use --add-dir or /add-dir to allow it", absPath)
}

func guardedAbs(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	tail := []string{}
	cur := abs
	for {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		cur = parent
	}
	resolved, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return abs, nil
	}
	if len(tail) > 0 {
		parts := append([]string{resolved}, tail...)
		resolved = filepath.Join(parts...)
	}
	return resolved, nil
}

// guardedRootPath opens the canonical parent directory of a path and returns
// the basename to use with os.Root. The permission check happens before the
// root is opened; os.Root then pins the directory handle and closes the
// symlink/rename race between validation and the actual file operation.
func guardedRootPath(ctx context.Context, path string) (*os.Root, string, error) {
	if err := validatePathAllowed(ctx, path); err != nil {
		return nil, "", err
	}
	return openGuardedRoot(resolveToolPath(ctx, path))
}

// openGuardedRoot pins the canonical parent directory of a path with os.Root
// but performs no allowed-directory check. It is reserved for internal
// callers (the pinned file helpers) that are not driven by the model and
// therefore have no ToolContext to enforce against.
func openGuardedRoot(path string) (*os.Root, string, error) {
	absPath, err := guardedAbs(path)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(filepath.Dir(absPath))
	if err != nil {
		return nil, "", fmt.Errorf("open guarded parent: %w", err)
	}
	return root, filepath.Base(absPath), nil
}

func readGuardedFile(ctx context.Context, path string) ([]byte, error) {
	root, name, err := guardedRootPath(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(name)
}

func writeGuardedFile(ctx context.Context, path string, data []byte, perm os.FileMode) error {
	// P1-4: capture the pre-write baseline and post-write shadow copy for
	// agent-hunk attribution when the engine has wired the hooks.
	notifyBeforeFileMutate(ctx, path)
	root, name, err := guardedRootPath(ctx, path)
	if err != nil {
		// Denied/unwritable paths are not audit-logged: the AuditEntry
		// schema has no outcome field and /audit counts modifications;
		// denials are already recorded in the securitylog.
		return err
	}
	defer func() { _ = root.Close() }()
	action := "write"
	if _, serr := root.Stat(name); serr != nil {
		action = "create"
	}
	if err := root.WriteFile(name, data, perm); err != nil {
		return err
	}
	notifyAfterFileMutate(ctx, path)
	// Best-effort accountability record; never fails the write.
	recordFileAudit(ctx, path, action, len(data))
	return nil
}

// readPinnedFile and writePinnedFile are for lower-level tool APIs that do not
// carry a context. They still pin the canonical parent directory with os.Root,
// preventing a symlink swap between path resolution and the file operation,
// but deliberately skip the allowed-directory check (there is no ToolContext
// to enforce).
func readPinnedFile(path string) ([]byte, error) {
	root, name, err := openGuardedRoot(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(name)
}

func writePinnedFile(path string, data []byte, perm os.FileMode) error {
	root, name, err := openGuardedRoot(path)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.WriteFile(name, data, perm)
}

// ReadPinnedFile exposes the same root-pinned read for engine components that
// already depend on the tool package but do not carry a ToolContext.
func ReadPinnedFile(path string) ([]byte, error) { return readPinnedFile(path) }

// WritePinnedFile exposes the same root-pinned write for engine components.
func WritePinnedFile(path string, data []byte, perm os.FileMode) error {
	return writePinnedFile(path, data, perm)
}

func sameOrWithin(path, root string) bool {
	path = filepath.Clean(path)
	root = filepath.Clean(root)
	if sameFilePath(path, root) {
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func sameFilePath(a, b string) bool {
	if filepath.Separator == '\\' {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// ChildDirectory resolves a delegated workspace against the parent's allowed roots.
func ChildDirectory(ctx context.Context, workspace string, extra []string, requested string) (string, error) {
	ctx = WithToolContext(ctx, &ToolContext{WorkingDir: workspace, AllowedDirectories: extra})
	if err := validatePathAllowed(ctx, requested); err != nil {
		return "", err
	}
	path, err := guardedAbs(resolveToolPath(ctx, requested))
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("child workspace %q must be a directory", path)
	}
	return path, nil
}
