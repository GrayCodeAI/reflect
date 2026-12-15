package mockup

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int, fill color.NRGBA, accent *image.Rectangle, accentColor color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := fill
			if accent != nil && image.Pt(x, y).In(*accent) {
				c = accentColor
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func TestDiffPNGBytesDetectsPixelChangesAndGeneratesDiffOverlay(t *testing.T) {
	base := makeTestPNG(t, 10, 10, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, nil, color.NRGBA{})
	rect := image.Rect(0, 0, 5, 2) // 10 pixels out of 100 = 10%
	curr := makeTestPNG(t, 10, 10, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, &rect, color.NRGBA{R: 10, G: 20, B: 30, A: 255})

	res, diffBytes, err := DiffPNGBytes(base, curr, VisualDiffOptions{
		ThresholdPercent: 5.0,
		GenerateDiffPNG:  true,
	})
	if err != nil {
		t.Fatalf("DiffPNGBytes: %v", err)
	}
	if !res.DimensionsMatch || res.TotalPixels != 100 || res.ChangedPixels != 10 {
		t.Fatalf("unexpected diff counts: %+v", res)
	}
	if res.Passed {
		t.Fatalf("expected diff 10%% > 5%% threshold to fail")
	}
	if len(diffBytes) == 0 {
		t.Fatalf("expected non-empty diff PNG bytes")
	}
	if _, err := png.Decode(bytes.NewReader(diffBytes)); err != nil {
		t.Fatalf("diff overlay is not a valid PNG: %v", err)
	}
}

func TestSaveBaselineDiffAgainstBaselineAndBuildReviewSnapshot(t *testing.T) {
	dir := t.TempDir()
	htmlPath := filepath.Join(dir, "index.html")
	if err := os.WriteFile(htmlPath, []byte("<html><body><h1>V1</h1></body></html>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	basePNG := makeTestPNG(t, 8, 8, color.NRGBA{R: 240, G: 240, B: 240, A: 255}, nil, color.NRGBA{})
	if _, _, err := SaveBaseline(dir, "index.html", basePNG); err != nil {
		t.Fatalf("SaveBaseline: %v", err)
	}

	// Update HTML + verified screenshot slightly.
	if err := os.WriteFile(htmlPath, []byte("<html><body><h1>V2</h1><p>Added</p></body></html>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rect := image.Rect(0, 0, 2, 2) // 4/64 = 6.25%
	currPNG := makeTestPNG(t, 8, 8, color.NRGBA{R: 240, G: 240, B: 240, A: 255}, &rect, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	if err := os.WriteFile(filepath.Join(dir, ".verify-index.html.png"), currPNG, 0o600); err != nil {
		t.Fatal(err)
	}

	diff, err := DiffAgainstBaseline(dir, "index.html", VisualDiffOptions{
		ThresholdPercent: 10.0,
		GenerateDiffPNG:  true,
	})
	if err != nil {
		t.Fatalf("DiffAgainstBaseline: %v", err)
	}
	if !diff.Passed || diff.ChangedPixels != 4 || diff.HTMLUnchanged {
		t.Fatalf("unexpected diff result: %+v", diff)
	}
	if diff.DiffImagePath == "" {
		t.Fatalf("expected diff image path")
	}

	payload, err := BuildReviewSnapshot("checkout-flow", dir, "index.html", "desktop", map[string]interface{}{"passed": true})
	if err != nil {
		t.Fatalf("BuildReviewSnapshot: %v", err)
	}
	if len(payload.HTMLSHA256) != 64 || !strings.HasPrefix(payload.PreviewPNGDataURI, "data:image/png;base64,") {
		t.Fatalf("unexpected review snapshot payload: %+v", payload)
	}
}
