package cmd

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/attachment"
)

func TestIsImageExtension(t *testing.T) {
	tests := []struct {
		ext  string
		want bool
	}{
		{".png", true},
		{".jpg", true},
		{".jpeg", true},
		{".gif", true},
		{".webp", true},
		{".bmp", true},
		{".PNG", false}, // case-sensitive check
		{".txt", false},
		{".go", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := isImageExtension(tc.ext); got != tc.want {
			t.Errorf("isImageExtension(%q) = %v, want %v", tc.ext, got, tc.want)
		}
	}
}

func TestIsImageFile(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"screenshot.png", true},
		{"photo.jpg", true},
		{"image.jpeg", true},
		{"anim.gif", true},
		{"icon.webp", true},
		{"bitmap.bmp", true},
		{"readme.md", false},
		{"main.go", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := IsImageFile(tc.path); got != tc.want {
			t.Errorf("IsImageFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestReadImageFile(t *testing.T) {
	// Create a temp image file holding a real (1x1, decodable) PNG:
	// ReadImageFile now enforces the attachment pixel/byte caps, which
	// requires a decodable header.
	dir := t.TempDir()
	path := filepath.Join(dir, "test.png")
	if err := os.WriteFile(path, minimalPNG, 0o644); err != nil {
		t.Fatal(err)
	}

	att, err := ReadImageFile(path)
	if err != nil {
		t.Fatalf("ReadImageFile: %v", err)
	}
	if att.Base64 == "" {
		t.Error("Base64 should not be empty")
	}
	if att.MIMEType != "image/png" {
		t.Errorf("MIMEType = %q, want image/png", att.MIMEType)
	}
}

func TestReadImageFileNotFound(t *testing.T) {
	_, err := ReadImageFile("/nonexistent/image.png")
	if err == nil {
		t.Error("expected error for nonexistent file")
	}
}

func TestReadImageFileUnsupportedFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.txt")
	if err := os.WriteFile(path, []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := ReadImageFile(path)
	if err == nil {
		t.Error("expected error for unsupported format")
	}
}

// pngWithDimensions builds a PNG whose IHDR claims width x height (the
// header DecodeConfig reads), with a correct CRC and no body — enough for
// the pixel-cap check, and proof the cap is enforced from the header alone.
func pngWithDimensions(t *testing.T, width, height uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // color type RGBA
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	crcData := append([]byte("IHDR"), ihdr...)
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(crcData))
	return buf.Bytes()
}

func TestReadImageFileRejectsOversize(t *testing.T) {
	limits := attachment.DefaultLimits()
	dir := t.TempDir()
	path := filepath.Join(dir, "oversize.png")
	data := append(append([]byte{}, minimalPNG...), bytes.Repeat([]byte{0}, limits.MaxImageBytes)...)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadImageFile(path)
	if err == nil || !strings.Contains(err.Error(), "exceeds the maximum size") {
		t.Fatalf("ReadImageFile oversize error = %v, want maximum-size rejection (%d bytes)", err, limits.MaxImageBytes)
	}
}

func TestReadImageFileRejectsTooManyPixels(t *testing.T) {
	limits := attachment.DefaultLimits()
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.png")
	// 5000x4000 = 20Mpx > the 16Mpx cap, in a tiny header-only file.
	if err := os.WriteFile(path, pngWithDimensions(t, 5000, 4000), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadImageFile(path)
	if err == nil || !strings.Contains(err.Error(), "pixels") || !strings.Contains(err.Error(), "5000x4000") {
		t.Fatalf("ReadImageFile over-pixel error = %v, want pixel-cap rejection naming 5000x4000 (cap %d)", err, limits.MaxImagePixels)
	}
	// A within-cap header is admitted (caps are ceilings, not exact sizes).
	okPath := filepath.Join(dir, "ok.png")
	if err := os.WriteFile(okPath, pngWithDimensions(t, 100, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadImageFile(okPath); err != nil {
		t.Fatalf("ReadImageFile within pixel cap: %v", err)
	}
}

func TestReadImageFilesRejectsTooManyImages(t *testing.T) {
	limits := attachment.DefaultLimits()
	dir := t.TempDir()
	paths := make([]string, limits.MaxImagesPerMessage+1)
	for i := range paths {
		paths[i] = filepath.Join(dir, string(rune('a'+i))+".png")
		if err := os.WriteFile(paths[i], minimalPNG, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ReadImageFiles(paths); err == nil || !strings.Contains(err.Error(), "too many images") {
		t.Fatalf("ReadImageFiles over-count error = %v, want too-many-images rejection", err)
	}
	// Exactly at the cap is admitted.
	if _, err := ReadImageFiles(paths[:limits.MaxImagesPerMessage]); err != nil {
		t.Fatalf("ReadImageFiles at cap: %v", err)
	}
}

func TestValidateImageBatchSizesCaps(t *testing.T) {
	limits := attachment.DefaultLimits()
	// Combined cap: three individually-legal images over the aggregate.
	each := limits.MaxImageBytes - 1
	over := []int64{int64(each), int64(each), int64(each)}
	if err := validateImageBatchSizes(limits, over); err == nil || !strings.Contains(err.Error(), "combined") {
		t.Fatalf("validateImageBatchSizes combined error = %v, want combined-size rejection", err)
	}
	// Per-file cap inside the batch validator.
	if err := validateImageBatchSizes(limits, []int64{int64(limits.MaxImageBytes) + 1}); err == nil || !strings.Contains(err.Error(), "maximum size") {
		t.Fatalf("validateImageBatchSizes per-file error = %v, want maximum-size rejection", err)
	}
	// At-cap batch is admitted.
	atCap := []int64{int64(limits.MaxImageBytes), int64(limits.MaxMessageImageBytes - limits.MaxImageBytes)}
	if err := validateImageBatchSizes(limits, atCap); err != nil {
		t.Fatalf("validateImageBatchSizes at cap: %v", err)
	}
}

func TestReadImageBytes(t *testing.T) {
	data := []byte("fake image data")
	att := ReadImageBytes(data, "image/jpeg")
	if att.Base64 == "" {
		t.Error("Base64 should not be empty")
	}
	if att.MIMEType != "image/jpeg" {
		t.Errorf("MIMEType = %q, want image/jpeg", att.MIMEType)
	}
}

func TestReadImageBytesDefaultMIME(t *testing.T) {
	att := ReadImageBytes([]byte("data"), "")
	if att.MIMEType != "image/png" {
		t.Errorf("MIMEType = %q, want image/png (default)", att.MIMEType)
	}
}

func TestFormatImageMessage(t *testing.T) {
	msg := FormatImageMessage("Look at this", "/path/to/screenshot.png")
	if msg == "" {
		t.Error("message should not be empty")
	}
	if !strings.Contains(msg, "screenshot.png") {
		t.Error("message should contain filename")
	}
}

// minimalPNG is a valid 1x1 PNG (decodable by image.DecodeConfig).
var minimalPNG = []byte{
	0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x06, 0x00, 0x00, 0x00,
	0x1f, 0x15, 0xc4, 0x89,
	0x00, 0x00, 0x00, 0x0d, 'I', 'D', 'A', 'T', 'x', 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
	0x0d, 0x0a, 0x2d, 0xb4,
	0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82,
}

func TestEmitTerminalImageFallsBackWhenUnsupported(t *testing.T) {
	att := ReadImageBytes(minimalPNG, "image/png")
	t.Setenv("TERM_PROGRAM", "Apple_Terminal")
	t.Setenv("KITTY_PID", "")
	t.Setenv("KITTY_WINDOW_ID", "")
	t.Setenv("GHOSTTY_RESOURCES_DIR", "")
	emitted, err := emitTerminalImage(att)
	if err != nil {
		t.Fatalf("emitTerminalImage: %v", err)
	}
	if emitted {
		t.Error("must not emit on an unsupported terminal")
	}
}

func TestEmitTerminalImageNonPNG(t *testing.T) {
	att := ReadImageBytes([]byte("jpeg bytes"), "image/jpeg")
	emitted, err := emitTerminalImage(att)
	if err != nil {
		t.Fatalf("emitTerminalImage: %v", err)
	}
	if emitted {
		t.Error("non-PNG attachments must not emit")
	}
}

func TestEmitTerminalImageEmitsOnKitty(t *testing.T) {
	t.Setenv("KITTY_PID", "1234")
	att := ReadImageBytes(minimalPNG, "image/png")
	emitted, err := emitTerminalImage(att)
	if err != nil {
		t.Fatalf("emitTerminalImage: %v", err)
	}
	if !emitted {
		t.Error("must emit on a kitty terminal")
	}
}
