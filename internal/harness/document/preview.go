// Package document defines the document preview contract shared by the web host
// and native harness plugins.
package document

import "context"

// Provider renders user-selected bytes as text, table sections or a raster image.
// The format is one of text, markdown, docx, pptx, xlsx, pdf or image.
type Provider func(ctx context.Context, format string, data []byte) (View, error)

type Section struct {
	Title string     `json:"title"`
	Text  string     `json:"text,omitempty"`
	Rows  [][]string `json:"rows,omitempty"`
}

type View struct {
	Kind      string    `json:"kind"`
	Text      string    `json:"text,omitempty"`
	Sections  []Section `json:"sections,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
	// Raster holds the original PNG, JPEG or GIF bytes for an image preview.
	// The web host checks the image size and renders a bounded PNG.
	Pages  []RasterPage `json:"-"`
	Raster []byte       `json:"-"`
}

// RasterPage contains one rendered document page. Page numbers start at one.
type RasterPage struct {
	Page int
	Data []byte
}
