package mockup

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultChannelTolerance uint8   = 8
	defaultDiffThresholdPct float64 = 1.0
	maxReviewHTMLBytes              = 512 * 1024
	maxReviewPNGBytes               = 180 * 1024 // <= ~240 KiB base64, safely under Cloud 256 KiB cap
)

// VisualDiffOptions configures pixel and HTML comparison sensitivity.
type VisualDiffOptions struct {
	ChannelTolerance uint8
	ThresholdPercent float64
	GenerateDiffPNG  bool
}

// VisualDiffResult reports pixel-level and structural HTML diff metrics between
// a baseline mockup snapshot and the current iteration.
type VisualDiffResult struct {
	BaselinePath     string  `json:"baseline_path,omitempty"`
	CurrentPath      string  `json:"current_path,omitempty"`
	DiffImagePath    string  `json:"diff_image_path,omitempty"`
	Width            int     `json:"width,omitempty"`
	Height           int     `json:"height,omitempty"`
	DimensionsMatch  bool    `json:"dimensions_match"`
	TotalPixels      int     `json:"total_pixels"`
	ChangedPixels    int     `json:"changed_pixels"`
	DiffPercent      float64 `json:"diff_percent"`
	ThresholdPercent float64 `json:"threshold_percent"`
	Passed           bool    `json:"passed"`
	HTMLAddedLines   int     `json:"html_added_lines"`
	HTMLRemovedLines int     `json:"html_removed_lines"`
	HTMLUnchanged    bool    `json:"html_unchanged"`
	Summary          string  `json:"summary"`
}

// ReviewSnapshotPayload is a self-contained read-only snapshot ready to publish
// to GrayCode Cloud (`POST /v1/mockup-snapshots`).
type ReviewSnapshotPayload struct {
	SpecSlug          string                 `json:"spec_slug"`
	Name              string                 `json:"name"`
	Variant           string                 `json:"variant,omitempty"`
	HTMLContent       string                 `json:"html_content"`
	HTMLSHA256        string                 `json:"html_sha256"`
	PreviewPNGDataURI string                 `json:"preview_png_data_uri,omitempty"`
	VerifyReport      map[string]interface{} `json:"verify_report,omitempty"`
}

// DiffPNGBytes compares two PNG images pixel-by-pixel and optionally returns an
// annotated PNG highlighting changed pixels in red over a dimmed current image.
func DiffPNGBytes(baselinePNG, currentPNG []byte, opts VisualDiffOptions) (VisualDiffResult, []byte, error) {
	baseImg, err := png.Decode(bytes.NewReader(baselinePNG))
	if err != nil {
		return VisualDiffResult{}, nil, fmt.Errorf("decode baseline png: %w", err)
	}
	currImg, err := png.Decode(bytes.NewReader(currentPNG))
	if err != nil {
		return VisualDiffResult{}, nil, fmt.Errorf("decode current png: %w", err)
	}

	tol := opts.ChannelTolerance
	if tol == 0 {
		tol = defaultChannelTolerance
	}
	threshold := opts.ThresholdPercent
	if threshold <= 0 {
		threshold = defaultDiffThresholdPct
	}

	bb := baseImg.Bounds()
	cb := currImg.Bounds()
	bw, bh := bb.Dx(), bb.Dy()
	cw, ch := cb.Dx(), cb.Dy()
	w := max(bw, cw)
	h := max(bh, ch)
	total := w * h

	var diffCanvas *image.NRGBA
	if opts.GenerateDiffPNG && w > 0 && h > 0 {
		diffCanvas = image.NewNRGBA(image.Rect(0, 0, w, h))
	}

	changed := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			inBase := x < bw && y < bh
			inCurr := x < cw && y < ch
			if !inBase || !inCurr {
				changed++
				if diffCanvas != nil {
					diffCanvas.SetNRGBA(x, y, color.NRGBA{R: 255, G: 40, B: 80, A: 255})
				}
				continue
			}
			c1, _ := color.NRGBAModel.Convert(baseImg.At(bb.Min.X+x, bb.Min.Y+y)).(color.NRGBA)
			c2, _ := color.NRGBAModel.Convert(currImg.At(cb.Min.X+x, cb.Min.Y+y)).(color.NRGBA)
			if absDiffU8(c1.R, c2.R) > tol ||
				absDiffU8(c1.G, c2.G) > tol ||
				absDiffU8(c1.B, c2.B) > tol ||
				absDiffU8(c1.A, c2.A) > tol {
				changed++
				if diffCanvas != nil {
					diffCanvas.SetNRGBA(x, y, color.NRGBA{R: 255, G: 40, B: 80, A: 255})
				}
			} else if diffCanvas != nil {
				// Dim matching pixels so changed regions stand out clearly.
				diffCanvas.SetNRGBA(x, y, color.NRGBA{
					R: uint8((int(c2.R) + 255*2) / 3),
					G: uint8((int(c2.G) + 255*2) / 3),
					B: uint8((int(c2.B) + 255*2) / 3),
					A: 255,
				})
			}
		}
	}

	var diffPct float64
	if total > 0 {
		diffPct = float64(changed) * 100.0 / float64(total)
	}
	res := VisualDiffResult{
		Width:            w,
		Height:           h,
		DimensionsMatch:  bw == cw && bh == ch,
		TotalPixels:      total,
		ChangedPixels:    changed,
		DiffPercent:      diffPct,
		ThresholdPercent: threshold,
		Passed:           diffPct <= threshold,
	}
	res.Summary = fmt.Sprintf("visual diff %.2f%% (%d/%d px changed; threshold %.2f%%)",
		res.DiffPercent, res.ChangedPixels, res.TotalPixels, res.ThresholdPercent)

	var diffBytes []byte
	if diffCanvas != nil {
		var buf bytes.Buffer
		if err := png.Encode(&buf, diffCanvas); err != nil {
			return VisualDiffResult{}, nil, fmt.Errorf("encode diff png: %w", err)
		}
		diffBytes = buf.Bytes()
	}
	return res, diffBytes, nil
}

// DiffHTMLStructural computes added and removed non-empty normalized lines
// between baselineHTML and currentHTML.
func DiffHTMLStructural(baselineHTML, currentHTML string) (added, removed int, unchanged bool) {
	baseLines := normalizedLines(baselineHTML)
	currLines := normalizedLines(currentHTML)
	if len(baseLines) == len(currLines) {
		same := true
		for i := range baseLines {
			if baseLines[i] != currLines[i] {
				same = false
				break
			}
		}
		if same {
			return 0, 0, true
		}
	}
	baseCounts := make(map[string]int, len(baseLines))
	for _, l := range baseLines {
		baseCounts[l]++
	}
	currCounts := make(map[string]int, len(currLines))
	for _, l := range currLines {
		currCounts[l]++
	}
	for l, c := range currCounts {
		if d := c - baseCounts[l]; d > 0 {
			added += d
		}
	}
	for l, c := range baseCounts {
		if d := c - currCounts[l]; d > 0 {
			removed += d
		}
	}
	return added, removed, added == 0 && removed == 0
}

// SaveBaseline snapshots the current HTML file (and optional verified PNG
// screenshot) as a hidden baseline inside mockupsDir so subsequent iterations
// can visually diff against it.
func SaveBaseline(mockupsDir, rel string, screenshotPNG []byte) (htmlBaselinePath, pngBaselinePath string, err error) {
	safe := sanitizeArtifactName(rel)
	srcHTML := filepath.Join(mockupsDir, filepath.FromSlash(rel))
	htmlBytes, err := os.ReadFile(srcHTML) // #nosec G304 -- rel is validated inside mockupsDir by caller
	if err != nil {
		return "", "", fmt.Errorf("read mockup html %s: %w", rel, err)
	}
	htmlBaselinePath = filepath.Join(mockupsDir, ".baseline-"+safe+".html")
	if err := os.WriteFile(htmlBaselinePath, htmlBytes, 0o600); err != nil {
		return "", "", fmt.Errorf("write html baseline: %w", err)
	}
	if len(screenshotPNG) > 0 {
		pngBaselinePath = filepath.Join(mockupsDir, ".baseline-"+safe+".png")
		if err := os.WriteFile(pngBaselinePath, screenshotPNG, 0o600); err != nil {
			return htmlBaselinePath, "", fmt.Errorf("write png baseline: %w", err)
		}
	}
	return htmlBaselinePath, pngBaselinePath, nil
}

// DiffAgainstBaseline compares the current HTML and (when present) verified
// screenshot for rel against the saved hidden baseline in mockupsDir.
func DiffAgainstBaseline(mockupsDir, rel string, opts VisualDiffOptions) (VisualDiffResult, error) {
	safe := sanitizeArtifactName(rel)
	currHTMLPath := filepath.Join(mockupsDir, filepath.FromSlash(rel))
	baseHTMLPath := filepath.Join(mockupsDir, ".baseline-"+safe+".html")
	currPNGPath := filepath.Join(mockupsDir, ".verify-"+safe+".png")
	basePNGPath := filepath.Join(mockupsDir, ".baseline-"+safe+".png")

	currHTML, err := os.ReadFile(currHTMLPath) // #nosec G304 -- validated relative path inside mockupsDir
	if err != nil {
		return VisualDiffResult{}, fmt.Errorf("read current mockup %s: %w", rel, err)
	}
	baseHTML, baseHTMLErr := os.ReadFile(baseHTMLPath) // #nosec G304 -- derived hidden artifact inside mockupsDir
	currPNG, currPNGErr := os.ReadFile(currPNGPath)    // #nosec G304 -- derived hidden artifact inside mockupsDir
	basePNG, basePNGErr := os.ReadFile(basePNGPath)    // #nosec G304 -- derived hidden artifact inside mockupsDir

	if baseHTMLErr != nil && basePNGErr != nil {
		return VisualDiffResult{}, fmt.Errorf("no saved baseline for %s — run SpecMockup action='baseline' first", rel)
	}

	var res VisualDiffResult
	if currPNGErr == nil && basePNGErr == nil {
		var diffPNG []byte
		res, diffPNG, err = DiffPNGBytes(basePNG, currPNG, opts)
		if err != nil {
			return VisualDiffResult{}, err
		}
		res.BaselinePath = basePNGPath
		res.CurrentPath = currPNGPath
		if len(diffPNG) > 0 {
			diffPath := filepath.Join(mockupsDir, ".diff-"+safe+".png")
			if writeErr := os.WriteFile(diffPath, diffPNG, 0o600); writeErr == nil {
				res.DiffImagePath = diffPath
			}
		}
	} else {
		threshold := opts.ThresholdPercent
		if threshold <= 0 {
			threshold = defaultDiffThresholdPct
		}
		res = VisualDiffResult{
			BaselinePath:     baseHTMLPath,
			CurrentPath:      currHTMLPath,
			DimensionsMatch:  true,
			ThresholdPercent: threshold,
			Passed:           true,
		}
	}

	if baseHTMLErr == nil {
		added, removed, unchanged := DiffHTMLStructural(string(baseHTML), string(currHTML))
		res.HTMLAddedLines = added
		res.HTMLRemovedLines = removed
		res.HTMLUnchanged = unchanged
		if res.TotalPixels == 0 {
			res.Summary = fmt.Sprintf("HTML structural diff: +%d/-%d lines (no PNG screenshots to compare)", added, removed)
		} else {
			res.Summary = fmt.Sprintf("%s; HTML +%d/-%d lines", res.Summary, added, removed)
		}
	}
	return res, nil
}

// BuildReviewSnapshot packages a local HTML mockup (and optional compact PNG
// verification screenshot) into a bounded payload for GrayCode Cloud review links.
func BuildReviewSnapshot(slug, mockupsDir, rel, variant string, verifyReport map[string]interface{}) (ReviewSnapshotPayload, error) {
	if strings.TrimSpace(slug) == "" {
		return ReviewSnapshotPayload{}, fmt.Errorf("spec slug is required")
	}
	htmlPath := filepath.Join(mockupsDir, filepath.FromSlash(rel))
	htmlBytes, err := os.ReadFile(htmlPath) // #nosec G304 -- validated relative path inside mockupsDir
	if err != nil {
		return ReviewSnapshotPayload{}, fmt.Errorf("read mockup %s: %w", rel, err)
	}
	if len(htmlBytes) == 0 {
		return ReviewSnapshotPayload{}, fmt.Errorf("mockup %s is empty", rel)
	}
	if len(htmlBytes) > maxReviewHTMLBytes {
		return ReviewSnapshotPayload{}, fmt.Errorf("mockup %s exceeds %d byte cloud review limit", rel, maxReviewHTMLBytes)
	}
	sum := sha256.Sum256(htmlBytes)
	payload := ReviewSnapshotPayload{
		SpecSlug:     strings.TrimSpace(slug),
		Name:         rel,
		Variant:      strings.TrimSpace(variant),
		HTMLContent:  string(htmlBytes),
		HTMLSHA256:   hex.EncodeToString(sum[:]),
		VerifyReport: verifyReport,
	}
	pngPath := filepath.Join(mockupsDir, ".verify-"+sanitizeArtifactName(rel)+".png")
	if pngBytes, err := os.ReadFile(pngPath); err == nil && len(pngBytes) > 0 && len(pngBytes) <= maxReviewPNGBytes { // #nosec G304 -- derived hidden artifact inside mockupsDir
		payload.PreviewPNGDataURI = "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	}
	return payload, nil
}

func sanitizeArtifactName(rel string) string {
	replacer := strings.NewReplacer("/", "_", "\\", "_", "..", "_")
	name := replacer.Replace(strings.TrimSpace(rel))
	if name == "" {
		return "index.html"
	}
	return name
}

func normalizedLines(s string) []string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func absDiffU8(a, b uint8) uint8 {
	if a >= b {
		return a - b
	}
	return b - a
}
