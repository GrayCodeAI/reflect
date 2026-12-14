package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/toolsafety"
)

const presentMaxFilesDefault = 8

// DeliverableFileReferenceGuidance carries DeepSeek-Harness's desktop/web
// deliverable formatting and Markdown link conventions for models.
const DeliverableFileReferenceGuidance = "Prefer showing the primary results within your final response alongside a brief explanation. " +
	"Use ![Description](</absolute/path/to/image.png>) when an image supports an explanation or comparison. " +
	"Use [Description](</absolute/path/to/image.png>) when referring to an image or listing files. " +
	"Enclose Markdown file destinations in angle brackets, especially paths containing spaces. " +
	"Do not call Present just to list edited source files, or run commands to check whether a diff view will appear. " +
	"Use Present to publish complete deliverables, including images, documents, spreadsheets, and slide decks, when separate access helps the user. " +
	"Outside commands and code blocks, link mentions of existing files to their path with #L24 or #L24-L30 when exact lines are known."

// PresentedFileSpec records one validated, resolved deliverable declared via PresentTool.
type PresentedFileSpec struct {
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
	Bytes       int64  `json:"bytes"`
	Language    string `json:"language,omitempty"`
	LangHint    string `json:"lang_hint,omitempty"`
}

// PresentInput is the typed parameter payload for PresentTool.
type PresentInput struct {
	Files []PresentFileEntry `json:"files"`
}

// PresentFileEntry identifies one existing file deliverable.
type PresentFileEntry struct {
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
}

// PresentTool declares existing regular files inside the workspace as final
// user deliverables. Ported from DeepSeek-Harness @deepseek-ai/dsh-tool-present.
type PresentTool struct{}

func (PresentTool) Name() string      { return "Present" }
func (PresentTool) Aliases() []string { return []string{"present"} }
func (PresentTool) RiskLevel() string { return "low" }
func (PresentTool) Description() string {
	return "Declare 1-8 existing files as final deliverables for the user (reports, documents, charts, bundles). Fails if any path is missing, sensitive, outside the workspace, or not a regular file."
}

func (PresentTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"files": {
				Type:        "array",
				Description: "Up to 8 existing regular files to declare as final deliverables.",
				Items: &SchemaProperty{
					Type: "object",
					Properties: map[string]SchemaProperty{
						"path":        {Type: "string", Description: "Existing regular file path relative to working directory or absolute within allowed dirs"},
						"description": {Type: "string", Description: "Brief description for the user"},
					},
					Required: []string{"path"},
				},
			},
		},
		Required: []string{"files"},
	}
}

func (t PresentTool) Parameters() map[string]interface{} {
	return t.Schema().ToJSONSchema()
}

func (PresentTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[PresentInput]("Present", input)
	if err != nil {
		return "", err
	}
	if len(p.Files) == 0 || len(p.Files) > presentMaxFilesDefault {
		return "", fmt.Errorf("present accepts 1 to %d files (got %d)", presentMaxFilesDefault, len(p.Files))
	}
	results := make([]PresentedFileSpec, 0, len(p.Files))
	lines := make([]string, 0, len(p.Files))
	for _, entry := range p.Files {
		rawPath := strings.TrimSpace(entry.Path)
		if rawPath == "" {
			return "", fmt.Errorf("present requires a non-empty file path")
		}
		resolved := resolveToolPath(ctx, rawPath)
		if err := validatePathAllowed(ctx, resolved); err != nil {
			return "", err
		}
		if reason := IsSensitivePath(resolved); reason != "" {
			return "", fmt.Errorf("blocked: %s", reason)
		}
		linfo, err := os.Lstat(resolved)
		if err == nil && !linfo.Mode().IsRegular() && linfo.Mode()&os.ModeSymlink == 0 {
			return "", fmt.Errorf("FS_NOT_REGULAR_FILE: cannot present %s: not a regular file", rawPath)
		}
		if evalPath, err := filepath.EvalSymlinks(resolved); err == nil {
			if err := validatePathAllowed(ctx, evalPath); err != nil {
				return "", err
			}
			if reason := IsSensitivePath(evalPath); reason != "" {
				return "", fmt.Errorf("blocked: %s", reason)
			}
			resolved = evalPath
		}
		info, err := os.Stat(resolved)
		if err != nil {
			if os.IsNotExist(err) {
				return "", fmt.Errorf("FS_NOT_FOUND: cannot present %s: file not found", rawPath)
			}
			return "", fmt.Errorf("stat %s: %w", rawPath, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("FS_NOT_REGULAR_FILE: cannot present %s: not a regular file", rawPath)
		}

		lang := toolsafety.LanguageForPath(resolved)
		hint := toolsafety.ReadLangHintForPath(resolved)
		spec := PresentedFileSpec{
			Path:        resolved,
			Description: strings.TrimSpace(entry.Description),
			Bytes:       info.Size(),
			Language:    lang,
			LangHint:    hint,
		}
		results = append(results, spec)
		if lang != "" {
			lines = append(lines, fmt.Sprintf("Presented %s (%d bytes, %s)", resolved, info.Size(), lang))
		} else {
			lines = append(lines, fmt.Sprintf("Presented %s (%d bytes)", resolved, info.Size()))
		}
	}

	if tc := GetToolContext(ctx); tc != nil && tc.OnDeliverables != nil {
		tc.OnDeliverables(results)
	}
	return strings.Join(lines, "\n"), nil
}
