package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/mockup"
)

const maxMockupFileBytes = 2 * 1024 * 1024 // 2 MiB

var allowedMockupExtensions = map[string]bool{
	".html": true,
	".htm":  true,
	".css":  true,
	".js":   true,
	".svg":  true,
	".json": true,
}

// SpecMockupTool writes, previews (on an isolated ephemeral loopback server
// with live reload), lists, approves, and stops interactive HTML+CSS+JS
// prototypes stored under `.reflect/specs/<slug>/mockups/`.
type SpecMockupTool struct{}

// SpecMockupInput is the typed input for SpecMockupTool.
type SpecMockupInput struct {
	Action    string   `json:"action,omitempty"`
	Title     string   `json:"title,omitempty"`
	Filename  string   `json:"filename,omitempty"`
	Content   string   `json:"content,omitempty"`
	Open      *bool    `json:"open,omitempty"`
	Files     []string `json:"files,omitempty"`
	Notes     string   `json:"notes,omitempty"`
	Width     int      `json:"width,omitempty"`
	Height    int      `json:"height,omitempty"`
	Threshold float64  `json:"threshold,omitempty"`
}

func (SpecMockupTool) Name() string      { return "SpecMockup" }
func (SpecMockupTool) Aliases() []string { return []string{"spec_mockup", "mockup"} }
func (SpecMockupTool) Description() string {
	return "Create, iterate on, preview, and approve interactive HTML+CSS+JS mockups for the active /spec in .reflect/specs/<slug>/mockups/. " +
		"Serves prototypes from an isolated ephemeral loopback origin (127.0.0.1) with live reload so the user can click through core flows before implementation."
}

// Schema returns the typed input schema.
func (SpecMockupTool) Schema() ToolSchema {
	return ToolSchema{
		Type: "object",
		Properties: map[string]SchemaProperty{
			"action":    {Type: "string", Enum: []interface{}{"write", "preview", "verify", "baseline", "diff", "list", "approve", "stop"}, Description: "write (default), preview, verify (headless DOM/console/layout self-check + screenshot), baseline (save visual/HTML snapshot baseline), diff (pixel + HTML diff against saved baseline), list, approve, or stop."},
			"title":     {Type: "string", Description: "Optional short title to initialize the spec directory if writing a mockup before Proposal."},
			"filename":  {Type: "string", Description: "Relative filename under mockups/ (default: index.html). Allowed extensions: .html, .htm, .css, .js, .svg, .json."},
			"content":   {Type: "string", Description: "Full file content for action='write'."},
			"open":      {Type: "boolean", Description: "Whether to open the local preview URL in the user's browser (default: false for write, true for preview)."},
			"files":     {Type: "array", Description: "Optional list of approved mockup filenames for action='approve' (defaults to all files in mockups/).", Items: &SchemaProperty{Type: "string"}},
			"notes":     {Type: "string", Description: "User feedback or design notes recorded on action='approve'."},
			"width":     {Type: "integer", Description: "Optional viewport width in pixels for action='verify' (default 1280)."},
			"height":    {Type: "integer", Description: "Optional viewport height in pixels for action='verify' (default 800)."},
			"threshold": {Type: "number", Description: "Maximum allowed pixel diff percentage for action='diff' (default 1.0)."},
		},
	}
}

func (SpecMockupTool) Parameters() map[string]interface{} {
	return specMockupSchema.ToJSONSchema()
}

var specMockupSchema = SpecMockupTool{}.Schema()

func cleanMockupRelPath(name string) (string, error) {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	if name == "" {
		name = "index.html"
	}
	if strings.ContainsRune(name, '\x00') || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("invalid mockup filename %q", name)
	}
	cleaned := path.Clean(name)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("mockup filename %q escapes mockups directory", name)
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", fmt.Errorf("hidden or empty path segment in mockup filename %q", name)
		}
	}
	if cleaned == "approved.json" {
		return "", fmt.Errorf("approved.json is reserved for mockup approval metadata")
	}
	ext := strings.ToLower(path.Ext(cleaned))
	if !allowedMockupExtensions[ext] {
		return "", fmt.Errorf("unsupported mockup extension %q (allowed: .html, .htm, .css, .js, .svg, .json)", ext)
	}
	return cleaned, nil
}

func (SpecMockupTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	p, err := DecodeInput[SpecMockupInput]("SpecMockup", input)
	if err != nil {
		return "", err
	}
	action := strings.ToLower(strings.TrimSpace(p.Action))
	if action == "" {
		action = "write"
	}

	slug, err := specSlug(ctx)
	if err != nil {
		return "", err
	}

	switch action {
	case "write":
		if strings.TrimSpace(p.Content) == "" {
			return "", fmt.Errorf("content is required for action='write'")
		}
		if len(p.Content) > maxMockupFileBytes {
			return "", fmt.Errorf("mockup file too large: %d bytes (max %d)", len(p.Content), maxMockupFileBytes)
		}
		rel, err := cleanMockupRelPath(p.Filename)
		if err != nil {
			return "", err
		}
		if slug == "" {
			seed := strings.TrimSpace(p.Title)
			if seed == "" {
				seed = strings.TrimSuffix(path.Base(rel), path.Ext(rel))
			}
			slug = fmt.Sprintf("%s-%d", slugify(seed), time.Now().Unix())
			if err := setSpecSlug(ctx, slug); err != nil {
				return "", err
			}
		}
		if !reSpecSlug.MatchString(slug) {
			return "", fmt.Errorf("invalid active spec slug")
		}
		cwd, err := workspaceDir(ctx)
		if err != nil {
			return "", err
		}
		mockupsDir := filepath.Join(cwd, ".reflect", "specs", slug, "mockups")
		target := filepath.Join(mockupsDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return "", fmt.Errorf("mkdir mockups: %w", err)
		}
		if err := os.WriteFile(target, []byte(p.Content), 0o600); err != nil {
			return "", fmt.Errorf("write mockup %s: %w", rel, err)
		}

		srv, err := mockup.DefaultManager().Ensure(slug, mockupsDir)
		if err != nil {
			return "", fmt.Errorf("start mockup preview server: %w", err)
		}
		srv.NotifyChange()
		previewURL := srv.FileURL(rel)

		opened := false
		if p.Open != nil && *p.Open {
			if tc := GetToolContext(ctx); tc != nil && tc.OpenBrowserFn != nil {
				if openErr := tc.OpenBrowserFn(previewURL); openErr == nil {
					opened = true
				}
			}
		}
		res := map[string]interface{}{
			"slug":        slug,
			"file":        rel,
			"path":        target,
			"preview_url": previewURL,
			"live_reload": true,
			"opened":      opened,
		}
		b, _ := json.Marshal(res)
		return string(b), nil

	case "preview":
		if slug == "" {
			return "", fmt.Errorf("no active spec — write a mockup or Proposal first")
		}
		dir, err := specDir(ctx)
		if err != nil {
			return "", err
		}
		mockupsDir := filepath.Join(dir, "mockups")
		files, err := mockup.ListFiles(mockupsDir)
		if err != nil {
			return "", err
		}
		srv, err := mockup.DefaultManager().Ensure(slug, mockupsDir)
		if err != nil {
			return "", fmt.Errorf("start mockup preview server: %w", err)
		}
		previewURL := srv.URL()
		if strings.TrimSpace(p.Filename) != "" {
			rel, err := cleanMockupRelPath(p.Filename)
			if err != nil {
				return "", err
			}
			previewURL = srv.FileURL(rel)
		}
		shouldOpen := true
		if p.Open != nil {
			shouldOpen = *p.Open
		}
		opened := false
		if shouldOpen {
			if tc := GetToolContext(ctx); tc != nil && tc.OpenBrowserFn != nil {
				if openErr := tc.OpenBrowserFn(previewURL); openErr == nil {
					opened = true
				}
			}
		}
		res := map[string]interface{}{
			"slug":        slug,
			"preview_url": previewURL,
			"files":       files,
			"live_reload": true,
			"opened":      opened,
		}
		b, _ := json.Marshal(res)
		return string(b), nil

	case "list":
		if slug == "" {
			return "No active spec.", nil
		}
		dir, err := specDir(ctx)
		if err != nil {
			return "", err
		}
		mockupsDir := filepath.Join(dir, "mockups")
		files, err := mockup.ListFiles(mockupsDir)
		if err != nil {
			return "", err
		}
		rec, approved, _ := mockup.LoadApproval(mockupsDir)
		url := ""
		if srv, ok := mockup.DefaultManager().Get(slug); ok {
			url = srv.URL()
		}
		res := map[string]interface{}{
			"slug":        slug,
			"files":       files,
			"approved":    approved,
			"notes":       rec.Notes,
			"preview_url": url,
		}
		b, _ := json.Marshal(res)
		return string(b), nil

	case "verify":
		if slug == "" {
			return "", fmt.Errorf("no active spec — write a mockup first")
		}
		dir, err := specDir(ctx)
		if err != nil {
			return "", err
		}
		res, err := VerifySpecMockup(ctx, slug, filepath.Join(dir, "mockups"), p.Filename, p.Width, p.Height)
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(res)
		return string(b), nil

	case "baseline":
		if slug == "" {
			return "", fmt.Errorf("no active spec — write a mockup first")
		}
		dir, err := specDir(ctx)
		if err != nil {
			return "", err
		}
		mockupsDir := filepath.Join(dir, "mockups")
		files, err := mockup.ListFiles(mockupsDir)
		if err != nil {
			return "", err
		}
		rel, err := pickMockupFileForVerify(p.Filename, files)
		if err != nil {
			return "", err
		}
		var pngBytes []byte
		if verifyPNG, readErr := os.ReadFile(filepath.Join(mockupsDir, ".verify-"+sanitizeMockupArtifactName(rel)+".png")); readErr == nil { // #nosec G304 -- derived hidden artifact inside mockupsDir
			pngBytes = verifyPNG
		}
		htmlBase, pngBase, err := mockup.SaveBaseline(mockupsDir, rel, pngBytes)
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(map[string]interface{}{
			"slug":          slug,
			"file":          rel,
			"html_baseline": htmlBase,
			"png_baseline":  pngBase,
		})
		return string(b), nil

	case "diff":
		if slug == "" {
			return "", fmt.Errorf("no active spec — write a mockup first")
		}
		dir, err := specDir(ctx)
		if err != nil {
			return "", err
		}
		mockupsDir := filepath.Join(dir, "mockups")
		files, err := mockup.ListFiles(mockupsDir)
		if err != nil {
			return "", err
		}
		rel, err := pickMockupFileForVerify(p.Filename, files)
		if err != nil {
			return "", err
		}
		diffRes, err := mockup.DiffAgainstBaseline(mockupsDir, rel, mockup.VisualDiffOptions{
			ThresholdPercent: p.Threshold,
			GenerateDiffPNG:  true,
		})
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(diffRes)
		return string(b), nil

	case "approve":
		if slug == "" {
			return "", fmt.Errorf("no active spec")
		}
		dir, err := specDir(ctx)
		if err != nil {
			return "", err
		}
		mockupsDir := filepath.Join(dir, "mockups")
		files, err := mockup.ListFiles(mockupsDir)
		if err != nil {
			return "", err
		}
		if len(files) == 0 {
			return "", fmt.Errorf("no mockup files found under %s", mockupsDir)
		}
		rec, err := mockup.SaveApproval(mockupsDir, p.Files, p.Notes)
		if err != nil {
			return "", fmt.Errorf("save mockup approval: %w", err)
		}
		return fmt.Sprintf("Approved %d mockup file(s) for spec %s: %s", len(rec.Files), slug, strings.Join(rec.Files, ", ")), nil

	case "stop":
		if slug == "" {
			return "No active spec preview server.", nil
		}
		if mockup.DefaultManager().Stop(slug) {
			return fmt.Sprintf("Stopped mockup preview server for spec %s.", slug), nil
		}
		return fmt.Sprintf("No running mockup preview server for spec %s.", slug), nil

	default:
		return "", fmt.Errorf("unknown action %q (want write, preview, verify, baseline, diff, list, approve, or stop)", p.Action)
	}
}
