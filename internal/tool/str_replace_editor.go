package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

const (
	strReplaceMaxResponseChars = 16000
	strReplaceResponseClipped  = "<response clipped><NOTE>To save on context only part of this file has been shown to you. You should retry this tool after you have searched inside the file with grep in order to find the line numbers of what you are looking for.</NOTE>"
	strReplaceSnippetContext   = 4
)

// StrReplaceEditorTool implements the DeepSeek-Harness str_replace_editor tool:
// line-numbered view (and shallow directory listing), create, str_replace, and
// insert commands behind Reflect's path, sensitivity, credential, and backup guards.
type StrReplaceEditorTool struct{}

func (StrReplaceEditorTool) Name() string        { return "StrReplaceEditor" }
func (StrReplaceEditorTool) Aliases() []string   { return []string{"str_replace_editor"} }
func (StrReplaceEditorTool) RiskLevel() string   { return "medium" }
func (StrReplaceEditorTool) Description() string { return strReplaceEditorDescription }

const strReplaceEditorDescription = `Custom editing tool for viewing, creating and editing files.
* view: inspect file contents with line numbers (supports optional view_range [start, end], where -1 means EOF) or list directory contents up to 2 levels deep.
* create: create a new file with file_text (fails if the file already exists).
* str_replace: replace a single unique occurrence of old_str with new_str.
* insert: insert new_str after insert_line (0 inserts at the beginning of the file).`

// StrReplaceEditorInput is the typed parameter payload for StrReplaceEditorTool.
type StrReplaceEditorInput struct {
	Command    string  `json:"command"`
	Path       string  `json:"path"`
	FilePath   string  `json:"file_path"`
	FileText   *string `json:"file_text"`
	InsertLine *int    `json:"insert_line"`
	NewStr     *string `json:"new_str"`
	OldStr     *string `json:"old_str"`
	ViewRange  []int   `json:"view_range"`
}

func (StrReplaceEditorTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"command": {
				Type:        "string",
				Description: "The operation to perform: view, create, str_replace, or insert",
				Enum:        []interface{}{"view", "create", "str_replace", "insert"},
			},
			"path": {
				Type:        "string",
				Description: "Path to the target file or directory",
			},
			"file_path": {
				Type:        "string",
				Description: "Archive-compatible alias for path",
			},
			"file_text": {
				Type:        "string",
				Description: "Full file contents used with command=create",
			},
			"insert_line": {
				Type:        "integer",
				Description: "0-based line number after which to insert new_str with command=insert",
			},
			"new_str": {
				Type:        "string",
				Description: "Replacement or inserted text for str_replace or insert",
			},
			"old_str": {
				Type:        "string",
				Description: "Exact unique text to replace for command=str_replace",
			},
			"view_range": {
				Type:        "array",
				Description: "Optional 1-indexed [start, end] line range for command=view (-1 for end means EOF)",
				Items:       &SchemaProperty{Type: "integer"},
			},
		},
		Required: []string{"command", "path"},
	}
}

func (t StrReplaceEditorTool) Parameters() map[string]interface{} {
	return t.Schema().ToJSONSchema()
}

func (StrReplaceEditorTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[StrReplaceEditorInput]("StrReplaceEditor", input)
	if err != nil {
		return "", err
	}
	rawPath := strings.TrimSpace(p.Path)
	if rawPath == "" {
		rawPath = strings.TrimSpace(p.FilePath)
	}
	if rawPath == "" {
		return "", fmt.Errorf("path is required")
	}
	path := resolveToolPath(ctx, rawPath)
	if err := validatePathAllowed(ctx, path); err != nil {
		return "", err
	}
	if reason := IsSensitivePath(path); reason != "" {
		return "", fmt.Errorf("blocked: %s", reason)
	}
	if rdir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		path = filepath.Join(rdir, filepath.Base(path))
	}

	switch p.Command {
	case "view":
		return executeStrReplaceView(ctx, path, p.ViewRange)
	case "create":
		return executeStrReplaceCreate(ctx, path, p.FileText)
	case "str_replace":
		return executeStrReplaceReplace(ctx, path, p.OldStr, p.NewStr)
	case "insert":
		return executeStrReplaceInsert(ctx, path, p.InsertLine, p.NewStr)
	default:
		return "", fmt.Errorf("unsupported command %q; expected view, create, str_replace, or insert", p.Command)
	}
}

func ensureStrReplaceWritable(ctx context.Context, path string) error {
	if tc := GetToolContext(ctx); tc != nil && tc.Protected != nil && tc.Protected.IsProtected(path) {
		return fmt.Errorf("path %s is protected (read-only)", path)
	}
	return nil
}

func executeStrReplaceView(ctx context.Context, path string, viewRange []int) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("FS_NOT_FOUND: path does not exist: %s", path)
		}
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if info.IsDir() {
		if len(viewRange) > 0 {
			return "", fmt.Errorf("view_range is not allowed when path is a directory")
		}
		return listStrReplaceDir(path)
	}
	if info.Size() > maxFileSize {
		return "", fmt.Errorf("file too large: %d bytes", info.Size())
	}
	data, err := readGuardedFile(ctx, path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	content := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(content, "\n")
	totalLines := len(lines)
	initLine := 1
	startLine := 1
	endLine := totalLines
	if len(viewRange) > 0 {
		if len(viewRange) != 2 {
			return "", fmt.Errorf("invalid view_range: expected [start, end], got %v", viewRange)
		}
		startLine, endLine = viewRange[0], viewRange[1]
		if startLine < 1 || startLine > totalLines {
			return "", fmt.Errorf("invalid view_range %v: start line %d out of range [1, %d]", viewRange, startLine, totalLines)
		}
		if endLine != -1 {
			if endLine < startLine {
				return "", fmt.Errorf("invalid view_range %v: end line %d < start line %d", viewRange, endLine, startLine)
			}
			if endLine > totalLines {
				endLine = totalLines
			}
		} else {
			endLine = totalLines
		}
		lines = lines[startLine-1 : endLine]
		initLine = startLine
	}
	header := fmt.Sprintf("Here's the content of %s with line numbers:", path)
	return clipStrReplaceOutput(formatNumberedLines(header, lines, initLine)), nil
}

func listStrReplaceDir(dir string) (string, error) {
	var entries []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == dir {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || name == "node_modules" || name == "__pycache__" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) > 2 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		display := p
		if d.IsDir() {
			display += string(filepath.Separator)
		}
		entries = append(entries, display)
		if len(parts) == 2 && d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("list %s: %w", dir, err)
	}
	sort.Strings(entries)
	body := "(empty directory)"
	if len(entries) > 0 {
		body = strings.Join(entries, "\n")
	}
	out := fmt.Sprintf("Here's the files and directories up to 2 levels deep in %s, excluding hidden items:\n%s\n", dir, body)
	return clipStrReplaceOutput(out), nil
}

func executeStrReplaceCreate(ctx context.Context, path string, fileText *string) (string, error) {
	if fileText == nil {
		return "", fmt.Errorf("file_text is required for command=create")
	}
	if err := ensureStrReplaceWritable(ctx, path); err != nil {
		return "", err
	}
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("FS_ALREADY_EXISTS: file already exists: %s", path)
	}
	if cred := DetectCredentials(*fileText); cred != "" {
		return "", fmt.Errorf("file_text contains a credential (%s) — refusing to create", cred)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("mkdir: %w", err)
	}
	if err := writeGuardedFile(ctx, path, []byte(*fileText), 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if autoCommitEnabled(ctx) {
		if err := AutoCommit(ctx, path, "StrReplaceEditor", "created file"); err != nil {
			slog.Warn("auto-commit failed", "path", path, "error", err)
		}
	}
	return fmt.Sprintf("File created successfully at: %s", path), nil
}

func executeStrReplaceReplace(ctx context.Context, path string, oldStr, newStr *string) (string, error) {
	if oldStr == nil || *oldStr == "" {
		return "", fmt.Errorf("old_str is required and non-empty for command=str_replace")
	}
	if newStr == nil {
		return "", fmt.Errorf("new_str is required for command=str_replace")
	}
	if err := ensureStrReplaceWritable(ctx, path); err != nil {
		return "", err
	}
	if cred := DetectCredentials(*newStr); cred != "" {
		return "", fmt.Errorf("new_str contains a credential (%s) — refusing to edit", cred)
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("FS_NOT_FOUND: file does not exist: %s", path)
		}
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if info.Size() > maxFileSize {
		return "", fmt.Errorf("file too large: %d bytes", info.Size())
	}
	raw, err := readGuardedFile(ctx, path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	lineEnding := "\n"
	if strings.Contains(string(raw), "\r\n") {
		lineEnding = "\r\n"
	}
	normContent := strings.ReplaceAll(string(raw), "\r\n", "\n")
	normOld := strings.ReplaceAll(*oldStr, "\r\n", "\n")
	normNew := strings.ReplaceAll(*newStr, "\r\n", "\n")

	occLines := occurrenceLineNumbers(normContent, normOld)
	if len(occLines) == 0 {
		return "", fmt.Errorf("FS_EDIT_NOT_FOUND: no replacement was performed, old_str did not appear verbatim in %s", path)
	}
	if len(occLines) > 1 {
		return "", fmt.Errorf("FS_AMBIGUOUS_EDIT: no replacement was performed. Multiple occurrences of old_str in lines %v in %s. Please ensure it is unique", occLines, path)
	}

	if _, backupErr := BackupFile(path); backupErr != nil {
		return "", fmt.Errorf("backup failed (refusing destructive write): %w", backupErr)
	}

	updatedNorm := strings.Replace(normContent, normOld, normNew, 1)
	diskContent := updatedNorm
	if lineEnding == "\r\n" {
		diskContent = strings.ReplaceAll(updatedNorm, "\n", "\r\n")
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	if err := writeGuardedFile(ctx, path, []byte(diskContent), mode); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if autoCommitEnabled(ctx) {
		if err := AutoCommit(ctx, path, "StrReplaceEditor", "replaced text"); err != nil {
			slog.Warn("auto-commit failed", "path", path, "error", err)
		}
	}

	replacementLine := occLines[0]
	lines := strings.Split(updatedNorm, "\n")
	startLine := max(1, replacementLine-strReplaceSnippetContext)
	endLine := min(len(lines), replacementLine+strings.Count(normNew, "\n")+strReplaceSnippetContext)
	header := fmt.Sprintf("The file %s has been edited. Here's the result of running `cat -n` on a snippet of %s:", path, path)
	out := clipStrReplaceOutput(formatNumberedLines(header, lines[startLine-1:endLine], startLine))
	if !IsBinaryContent([]byte(diskContent)) {
		out = appendHierarchyInstructions(ctx, path, out)
	}
	return out, nil
}

func executeStrReplaceInsert(ctx context.Context, path string, insertLine *int, newStr *string) (string, error) {
	if insertLine == nil {
		return "", fmt.Errorf("insert_line is required for command=insert")
	}
	if newStr == nil {
		return "", fmt.Errorf("new_str is required for command=insert")
	}
	if err := ensureStrReplaceWritable(ctx, path); err != nil {
		return "", err
	}
	if cred := DetectCredentials(*newStr); cred != "" {
		return "", fmt.Errorf("new_str contains a credential (%s) — refusing to insert", cred)
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("FS_NOT_FOUND: file does not exist: %s", path)
		}
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	if info.Size() > maxFileSize {
		return "", fmt.Errorf("file too large: %d bytes", info.Size())
	}
	raw, err := readGuardedFile(ctx, path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	lineEnding := "\n"
	if strings.Contains(string(raw), "\r\n") {
		lineEnding = "\r\n"
	}
	normContent := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(normContent, "\n")
	idx := *insertLine
	if idx < 0 || idx > len(lines) {
		return "", fmt.Errorf("invalid insert_line %d: must be in [0, %d]", idx, len(lines))
	}

	if _, backupErr := BackupFile(path); backupErr != nil {
		return "", fmt.Errorf("backup failed (refusing destructive write): %w", backupErr)
	}

	insertLines := strings.Split(strings.ReplaceAll(*newStr, "\r\n", "\n"), "\n")
	merged := slices.Concat(lines[:idx], insertLines, lines[idx:])
	updatedNorm := strings.Join(merged, "\n")
	diskContent := updatedNorm
	if lineEnding == "\r\n" {
		diskContent = strings.ReplaceAll(updatedNorm, "\n", "\r\n")
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	if err := writeGuardedFile(ctx, path, []byte(diskContent), mode); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if autoCommitEnabled(ctx) {
		if err := AutoCommit(ctx, path, "StrReplaceEditor", "inserted text"); err != nil {
			slog.Warn("auto-commit failed", "path", path, "error", err)
		}
	}

	startLine := max(1, idx+1-strReplaceSnippetContext)
	endLine := min(len(merged), idx+len(insertLines)+strReplaceSnippetContext)
	header := fmt.Sprintf("The file %s has been edited. Here's the result of running `cat -n` on a snippet of %s:", path, path)
	out := clipStrReplaceOutput(formatNumberedLines(header, merged[startLine-1:endLine], startLine))
	if !IsBinaryContent([]byte(diskContent)) {
		out = appendHierarchyInstructions(ctx, path, out)
	}
	return out, nil
}

func occurrenceLineNumbers(haystack, needle string) []int {
	var lines []int
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			break
		}
		abs := offset + idx
		lineNum := 1 + strings.Count(haystack[:abs], "\n")
		lines = append(lines, lineNum)
		offset = abs + max(1, len(needle))
	}
	return lines
}

func formatNumberedLines(header string, lines []string, startLine int) string {
	var b strings.Builder
	b.WriteString(header)
	for i, line := range lines {
		b.WriteByte('\n')
		fmt.Fprintf(&b, "%6d  %s", startLine+i, line)
	}
	return b.String()
}

func clipStrReplaceOutput(text string) string {
	runes := []rune(text)
	if len(runes) <= strReplaceMaxResponseChars {
		return text
	}
	return string(runes[:strReplaceMaxResponseChars]) + "\n" + strReplaceResponseClipped
}
