package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/GrayCodeAI/reflect/internal/harness/document"
	"github.com/GrayCodeAI/reflect/internal/toolsafety"
)

const (
	previewUpload   = 8 << 20
	previewText     = 64 << 10
	previewXML      = 4 << 20
	previewExpanded = 24 << 20
	previewTabs     = 16
	previewRows     = 100
	previewCols     = 24
)

type (
	documentSection = document.Section
	documentPreview document.View
)

// The browser sends bytes chosen by its file picker. This endpoint never opens
// a workspace or a host path, and does not store anything in the session.
func (s *Server) previewDocument(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "http://"+r.Host {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "choose a file in the local browser"})
		return
	}
	kind := r.URL.Query().Get("format")
	switch kind {
	case "text", "markdown", "image", "docx", "pptx", "xlsx", "pdf":
	default:
		writeJSON(w, http.StatusUnsupportedMediaType, ErrorResponse{Error: "unsupported preview format"})
		return
	}
	provider := s.browserDocument()
	if provider == nil {
		writeJSON(w, http.StatusForbidden, ErrorResponse{Error: "document previews are disabled by this profile"})
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, previewUpload))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, ErrorResponse{Error: "preview upload exceeds 8 MiB or could not be read"})
		return
	}
	v, err := provider(r.Context(), kind, data)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: err.Error()})
		return
	}
	if kind == "pdf" {
		pages, err := renderPDF(ctxOr(r), data)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: err.Error()})
			return
		}
		v.Pages = pages
	}
	if !previewFits(v) {
		writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: "document provider returned an oversized preview"})
		return
	}
	v.Kind = kind
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if kind == "image" || (kind == "pdf" && len(v.Pages) > 0) {
		raster := v.Raster
		if kind == "pdf" {
			raster = v.Pages[0].Data
		}
		b, err := renderDocumentImage(raster)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, ErrorResponse{Error: err.Error()})
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(b)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// Apply the same envelope to native providers before encoding their response.
func previewFits(view document.View) bool {
	if len(view.Sections) > previewTabs || len(view.Pages) > previewTabs || len(view.Text) > previewText || len(view.Raster) > previewUpload {
		return false
	}
	remaining := previewText - len(view.Text)
	for _, section := range view.Sections {
		remaining -= len(section.Title)
		if len(section.Text) > remaining || len(section.Rows) > previewRows {
			return false
		}
		remaining -= len(section.Text)
		for _, row := range section.Rows {
			if len(row) > previewCols {
				return false
			}
			for _, cell := range row {
				if len(cell) > remaining {
					return false
				}
				remaining -= len(cell)
			}
		}
	}
	return true
}

// LocalDocumentPreview is the built-in document.local harness provider.
func LocalDocumentPreview(ctx context.Context, kind string, data []byte) (document.View, error) {
	if kind == "pdf" {
		return document.View{Kind: kind}, nil
	}
	if kind == "image" {
		return document.View{Kind: kind, Raster: data}, nil
	}
	p := documentPreview{Kind: kind}
	remaining := previewText
	if kind == "markdown" || kind == "text" {
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return document.View{}, errors.New("this file is not UTF-8 text")
		}
		p.Text = p.take(string(data), &remaining)
	} else if err := p.readOffice(ctx, data); err != nil {
		return document.View{}, err
	}
	return document.View(p), nil
}

func (p *documentPreview) take(s string, remaining *int) string {
	if len(s) > *remaining {
		s = toolsafety.TruncateToUTF8Boundary(s, *remaining)
		p.Truncated = true
	}
	*remaining -= len(s)
	return s
}

func renderDocumentImage(data []byte) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png" && format != "gif") || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 4_000_000/cfg.Height {
		return nil, errors.New("choose a PNG, JPEG or GIF image of at most 4 million pixels")
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("invalid image data")
	}
	scale := max(cfg.Width, cfg.Height)
	width, height := cfg.Width, cfg.Height
	if scale > 1024 {
		width = max(1, int(int64(width)*1024/int64(scale)))
		height = max(1, int(int64(height)*1024/int64(scale)))
	}
	dst := image.NewNRGBA(image.Rect(0, 0, width, height))
	bounds := src.Bounds()
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			dst.Set(x, y, src.At(bounds.Min.X+int(int64(x)*int64(bounds.Dx())/int64(width)), bounds.Min.Y+int(int64(y)*int64(bounds.Dy())/int64(height))))
		}
	}
	var out bytes.Buffer
	if err = png.Encode(&out, dst); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func ctxOr(r *http.Request) context.Context { return r.Context() }

// renderPDF uses Poppler when installed. The input is written to a private
// temporary directory and the renderer receives fixed arguments only.
func renderPDF(ctx context.Context, data []byte) ([]document.RasterPage, error) {
	if len(data) > previewUpload || len(data) < 5 || string(data[:5]) != "%PDF-" {
		return nil, errors.New("choose a valid PDF file up to 8 MiB")
	}
	bin, err := exec.LookPath("pdftoppm")
	if err != nil {
		return nil, errors.New("PDF preview requires the pdftoppm utility")
	}
	dir, err := os.MkdirTemp("", "reflect-pdf-preview-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	input := filepath.Join(dir, "input.pdf")
	if err = os.WriteFile(input, data, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, "-f", "1", "-l", "8", "-scale-to", "1024", "-png", input, filepath.Join(dir, "page")) // #nosec G204 -- bin is pdftoppm from LookPath; input and output paths are inside our private temp dir
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("render PDF preview: %s", strings.TrimSpace(string(out)))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var pages []document.RasterPage
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "page-") || !strings.HasSuffix(entry.Name(), ".png") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(entry.Name(), "page-"), ".png"))
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		pages = append(pages, document.RasterPage{Page: n, Data: b})
	}
	if len(pages) == 0 {
		return nil, errors.New("PDF has no renderable pages")
	}
	if len(pages) > previewTabs {
		pages = pages[:previewTabs]
	}
	return pages, nil
}
