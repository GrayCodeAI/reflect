package cmd

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"  // register gif for image.DecodeConfig (pixel cap)
	_ "image/jpeg" // register jpeg for image.DecodeConfig (pixel cap)
	_ "image/png"  // register png for image.DecodeConfig (pixel cap)
	"io"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	_ "golang.org/x/image/bmp" // register bmp so DecodeConfig can enforce the pixel cap on .bmp files too

	"github.com/GrayCodeAI/reflect/internal/attachment"
	"github.com/GrayCodeAI/reflect/internal/tui"
	"github.com/GrayCodeAI/reflect/internal/ui/icons"
)

// ImageAttachment represents an image ready to be attached to a message.
type ImageAttachment struct {
	Base64   string
	MIMEType string
	FilePath string
}

// ReadImageFile reads an image file and returns a base64-encoded attachment.
// Supports common image formats: png, jpg, jpeg, gif, webp, bmp.
//
// The file is held to the same admission caps as the attachment store
// (attachment.DefaultLimits: per-file bytes and pixels, plus the per-message
// count/combined caps applied to the one-image batch): oversize or
// over-pixel files are rejected before any base64 copy is made. This closes
// the TUI bypass where ReadImageFile read whole files unchecked while the
// attachment path enforced 10MiB/16Mpx (audit §9, report G36/P0-3).
func ReadImageFile(path string) (*ImageAttachment, error) {
	limits := attachment.DefaultLimits()
	att, size, err := readImageFileWithLimits(path, limits)
	if err != nil {
		return nil, err
	}
	if err := validateImageBatchSizes(limits, []int64{size}); err != nil {
		return nil, err
	}
	return att, nil
}

// ReadImageFiles reads several image files as one message batch, enforcing
// the DefaultLimits caps across the batch: at most MaxImagesPerMessage
// images and MaxMessageImageBytes combined, on top of the per-file byte and
// pixel caps. Current TUI callers attach one image per turn (which the
// per-message caps trivially satisfy); this helper keeps the caps enforced
// if/when multi-image paste lands.
func ReadImageFiles(paths []string) ([]*ImageAttachment, error) {
	limits := attachment.DefaultLimits()
	// Fail fast on the count cap before touching the filesystem (zero sizes:
	// only the count is known at this point).
	if err := validateImageBatchSizes(limits, make([]int64, len(paths))); err != nil {
		return nil, err
	}
	atts := make([]*ImageAttachment, 0, len(paths))
	sizes := make([]int64, 0, len(paths))
	for _, path := range paths {
		att, size, err := readImageFileWithLimits(path, limits)
		if err != nil {
			return nil, err
		}
		atts = append(atts, att)
		sizes = append(sizes, size)
	}
	if err := validateImageBatchSizes(limits, sizes); err != nil {
		return nil, err
	}
	return atts, nil
}

// validateImageBatchSizes applies the per-message count and combined-byte
// caps (and, for completeness, the per-file byte cap) from limits.
func validateImageBatchSizes(limits attachment.Limits, sizes []int64) error {
	if len(sizes) > limits.MaxImagesPerMessage {
		return fmt.Errorf("too many images: %d exceeds the maximum of %d images per message", len(sizes), limits.MaxImagesPerMessage)
	}
	var total int64
	for _, size := range sizes {
		if size > int64(limits.MaxImageBytes) {
			return fmt.Errorf("image exceeds the maximum size (%d > %d bytes)", size, limits.MaxImageBytes)
		}
		total += size
	}
	if total > int64(limits.MaxMessageImageBytes) {
		return fmt.Errorf("images exceed the maximum combined size (%d > %d bytes)", total, limits.MaxMessageImageBytes)
	}
	return nil
}

func readImageFileWithLimits(path string, limits attachment.Limits) (*ImageAttachment, int64, error) {
	clean := filepath.Clean(path)

	info, err := os.Stat(clean)
	if err != nil {
		return nil, 0, fmt.Errorf("image file not found: %s", path)
	}
	if info.IsDir() {
		return nil, 0, fmt.Errorf("path is a directory, not an image: %s", path)
	}

	ext := strings.ToLower(filepath.Ext(clean))
	if !isImageExtension(ext) {
		return nil, 0, fmt.Errorf("unsupported image format: %s (supported: png, jpg, jpeg, gif, webp, bmp)", ext)
	}

	// Byte cap before reading: reject on stat size, then still bound the
	// read so a file swapped/grown after stat cannot bypass the cap.
	if info.Size() > int64(limits.MaxImageBytes) {
		return nil, 0, fmt.Errorf("image exceeds the maximum size (%d > %d bytes): %s", info.Size(), limits.MaxImageBytes, path)
	}
	f, err := os.Open(clean) // #nosec G304 -- clean is the caller-selected image path
	if err != nil {
		return nil, 0, fmt.Errorf("failed to read image: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, int64(limits.MaxImageBytes)+1))
	if err != nil {
		return nil, 0, fmt.Errorf("failed to read image: %w", err)
	}
	if len(data) > limits.MaxImageBytes {
		return nil, 0, fmt.Errorf("image exceeds the maximum size (%d > %d bytes): %s", len(data), limits.MaxImageBytes, path)
	}

	// Pixel cap from the decoded header (same overflow-safe comparison the
	// attachment store uses). An undecodable header is not a usable image
	// attachment, so it is rejected here rather than forwarded unchecked.
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, fmt.Errorf("invalid image %s: %w", path, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > limits.MaxImagePixels/cfg.Height {
		return nil, 0, fmt.Errorf("image dimensions %dx%d exceed the maximum of %d pixels: %s", cfg.Width, cfg.Height, limits.MaxImagePixels, path)
	}

	mimeType := mime.TypeByExtension(ext)
	if mimeType == "" {
		mimeType = "image/png" // default
	}
	return &ImageAttachment{
		Base64:   base64.StdEncoding.EncodeToString(data),
		MIMEType: mimeType,
		FilePath: clean,
	}, int64(len(data)), nil
}

// ReadImageBytes creates an ImageAttachment from raw bytes.
func ReadImageBytes(data []byte, mimeType string) *ImageAttachment {
	if mimeType == "" {
		mimeType = "image/png"
	}
	return &ImageAttachment{
		Base64:   base64.StdEncoding.EncodeToString(data),
		MIMEType: mimeType,
	}
}

// emitTerminalImage renders a PNG image to the terminal via the Kitty graphics
// protocol when the active terminal supports it (Gap-03). It returns true when
// the image was emitted so callers can annotate the message; false when the
// terminal lacks support (or the image is not a PNG) and the caller keeps its
// existing text rendering. Emission is best-effort — a failure never fails the
// turn and never touches the sanitized chat viewport.
func emitTerminalImage(att *ImageAttachment) (bool, error) {
	if att == nil || att.MIMEType != "image/png" {
		return false, nil
	}
	data, err := base64.StdEncoding.DecodeString(att.Base64)
	if err != nil {
		return false, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return false, err
	}
	return tui.EmitPNG(os.Stderr, data, cfg.Width, cfg.Height)
}

// isImageExtension returns true if the extension is a supported image format.
func isImageExtension(ext string) bool {
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	default:
		return false
	}
}

// IsImageFile returns true if the path points to a supported image file.
func IsImageFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return isImageExtension(ext)
}

// FormatImageMessage formats a user message with image attachment info for display.
func FormatImageMessage(content string, imgPath string) string {
	if content == "" {
		return fmt.Sprintf("%s [Image: %s]", icons.Image(), filepath.Base(imgPath))
	}
	return fmt.Sprintf("%s\n%s [Image: %s]", content, icons.Image(), filepath.Base(imgPath))
}

// extractImagePath looks for image file references in user input.
// It checks for:
//   - Direct file paths ending in image extensions
//   - @path/to/image.png syntax
//   - Drag-and-drop paths (quoted or unquoted)
//   - Paths with spaces (common in drag-and-drop)
//
// Returns empty string if no image is found.
func extractImagePath(text string) string {
	// Check for @-mentioned image paths
	if strings.Contains(text, "@") {
		parts := strings.Fields(text)
		for _, part := range parts {
			if strings.HasPrefix(part, "@") {
				candidate := strings.TrimPrefix(part, "@")
				candidate = strings.Trim(candidate, "\"'")
				if IsImageFile(candidate) {
					if _, err := os.Stat(candidate); err == nil {
						return candidate
					}
				}
			}
		}
	}

	// Check for direct file paths (possibly quoted)
	words := strings.Fields(text)
	for _, word := range words {
		clean := strings.Trim(word, "\"'")
		if IsImageFile(clean) {
			if _, err := os.Stat(clean); err == nil {
				return clean
			}
		}
	}

	// Check for drag-and-drop paths (often quoted with spaces)
	// Pattern: "path/to my image.png" or '/path/to my image.png'
	if strings.Contains(text, "\"") || strings.Contains(text, "'") {
		// Extract quoted strings
		quoted := extractQuotedPaths(text)
		for _, path := range quoted {
			if IsImageFile(path) {
				if _, err := os.Stat(path); err == nil {
					return path
				}
			}
		}
	}

	// Check if the entire text (trimmed) is an image path
	// This handles drag-and-drop where terminal pastes just the path
	trimmed := strings.TrimSpace(text)
	if IsImageFile(trimmed) {
		if _, err := os.Stat(trimmed); err == nil {
			return trimmed
		}
	}

	return ""
}

// IsPDFFile returns true if the path points to a PDF file.
func IsPDFFile(path string) bool {
	return strings.ToLower(filepath.Ext(path)) == ".pdf"
}

// ReadPDFText reads a PDF and extracts its text content using stdlib only.
//
// relay does not expose a native document/PDF content block, so PDFs are
// degraded to text and injected inline. This is a best-effort extractor: it
// inflates FlateDecode content streams and pulls text from PDF text-showing
// operators (Tj / TJ). It does not handle every PDF (encrypted, scanned-image,
// or exotic font encodings will yield little or no text); callers should treat
// empty output as "no extractable text" rather than an error.
//
// Swap in a dedicated PDF library (e.g. ledongthuc/pdf) for layout-aware
// extraction if one is added to go.mod; the interface here is intentionally
// stable so that change is internal.
func ReadPDFText(path string) (string, error) {
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		return "", fmt.Errorf("pdf file not found: %s", path)
	}
	if info.IsDir() {
		return "", fmt.Errorf("path is a directory, not a pdf: %s", path)
	}
	if !IsPDFFile(clean) {
		return "", fmt.Errorf("not a pdf file: %s", path)
	}
	data, err := os.ReadFile(clean)
	if err != nil {
		return "", fmt.Errorf("failed to read pdf: %w", err)
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return "", fmt.Errorf("not a valid pdf (missing %%PDF header): %s", path)
	}
	return extractPDFText(data), nil
}

var (
	pdfStreamRe = regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\nendstream`)
	// Text shown via (literal) Tj or [ ... ] TJ operators.
	pdfTjRe = regexp.MustCompile(`\((?:[^()\\]|\\.)*\)`)
)

// extractPDFText pulls readable text from raw PDF bytes. Exported behavior is
// covered by ReadPDFText; kept separate so tests can exercise byte input.
func extractPDFText(data []byte) string {
	var out strings.Builder
	for _, match := range pdfStreamRe.FindAllSubmatch(data, -1) {
		raw := match[1]
		content := raw
		// Try to inflate; if it isn't zlib-compressed, fall back to raw bytes.
		if inflated, ok := inflate(raw); ok {
			content = inflated
		}
		for _, lit := range pdfTjRe.FindAll(content, -1) {
			out.WriteString(decodePDFString(lit))
		}
	}
	return strings.TrimSpace(collapsePDFWhitespace(out.String()))
}

// inflate attempts zlib (FlateDecode) decompression of a PDF stream body.
func inflate(b []byte) ([]byte, bool) {
	r, err := zlib.NewReader(bytes.NewReader(bytes.TrimSpace(b)))
	if err != nil {
		return nil, false
	}
	defer func() { _ = r.Close() }()
	out, err := io.ReadAll(r)
	if err != nil || len(out) == 0 {
		return nil, false
	}
	return out, true
}

// decodePDFString converts a PDF literal string token like "(Hello\)world)"
// into its plain text, handling the common backslash escapes.
func decodePDFString(lit []byte) string {
	s := string(lit)
	s = strings.TrimPrefix(s, "(")
	s = strings.TrimSuffix(s, ")")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			next := s[i+1]
			switch next {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '(', ')', '\\':
				b.WriteByte(next)
			default:
				b.WriteByte(next)
			}
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String() + " "
}

// collapsePDFWhitespace squeezes runs of whitespace so extracted text reads
// cleanly when injected into a prompt.
func collapsePDFWhitespace(s string) string {
	var b strings.Builder
	prevSpace := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\r' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = r == '\n'
		b.WriteRune(r)
	}
	return b.String()
}

// extractPDFPath looks for a PDF file reference in user input, mirroring
// extractImagePath: it checks @-mentions, bare words, and quoted paths.
// Returns empty string if no existing PDF is found.
func extractPDFPath(text string) string {
	consider := func(candidate string) string {
		candidate = strings.Trim(candidate, "\"'")
		if IsPDFFile(candidate) {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate
			}
		}
		return ""
	}
	for _, part := range strings.Fields(text) {
		if strings.HasPrefix(part, "@") {
			if p := consider(strings.TrimPrefix(part, "@")); p != "" {
				return p
			}
		}
		if p := consider(part); p != "" {
			return p
		}
	}
	for _, q := range extractQuotedPaths(text) {
		if p := consider(q); p != "" {
			return p
		}
	}
	if p := consider(strings.TrimSpace(text)); p != "" {
		return p
	}
	return ""
}

// extractQuotedPaths extracts file paths from quoted strings in text.
func extractQuotedPaths(text string) []string {
	var paths []string
	inQuote := false
	quoteChar := byte(0)
	start := 0

	for i := 0; i < len(text); i++ {
		if !inQuote {
			if text[i] == '"' || text[i] == '\'' {
				inQuote = true
				quoteChar = text[i]
				start = i + 1
			}
		} else {
			if text[i] == quoteChar {
				paths = append(paths, text[start:i])
				inQuote = false
			}
		}
	}

	return paths
}
