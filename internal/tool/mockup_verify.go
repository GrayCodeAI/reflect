package tool

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	defaultMockupViewportWidth  = 1280
	defaultMockupViewportHeight = 800
	defaultMockupVerifyWait     = 300 * time.Millisecond
)

// MockupCheckResult captures automated headless verification output for an
// interactive HTML/CSS/JS mockup served over Reflect's loopback preview server.
type MockupCheckResult struct {
	Slug                  string                   `json:"slug"`
	File                  string                   `json:"file"`
	URL                   string                   `json:"url"`
	Passed                bool                     `json:"passed"`
	BrowserAvailable      bool                     `json:"browser_available"`
	ConsoleErrors         []string                 `json:"console_errors,omitempty"`
	Exceptions            []string                 `json:"exceptions,omitempty"`
	ViewportWidth         int                      `json:"viewport_width,omitempty"`
	ViewportHeight        int                      `json:"viewport_height,omitempty"`
	ScrollWidth           int                      `json:"scroll_width,omitempty"`
	ClientWidth           int                      `json:"client_width,omitempty"`
	BodyHeight            float64                  `json:"body_height,omitempty"`
	TextLength            int                      `json:"text_length,omitempty"`
	HasHorizontalOverflow bool                     `json:"has_horizontal_overflow,omitempty"`
	ScreenshotPath        string                   `json:"screenshot_path,omitempty"`
	VisualDiff            *mockup.VisualDiffResult `json:"visual_diff,omitempty"`
	Hint                  string                   `json:"hint,omitempty"`
}

type inspectedPage struct {
	consoleErrors  []string
	exceptions     []string
	viewportWidth  int
	viewportHeight int
	scrollWidth    int
	clientWidth    int
	bodyHeight     float64
	textLength     int
	screenshot     []byte
}

// mockupInspectorFn is a test seam allowing unit tests to verify VerifySpecMockup
// behavior without requiring a Chrome binary while keeping chromedp as the
// production implementation.
var mockupInspectorFn = inspectMockupURLChromedp

// VerifySpecMockup starts (or reuses) the isolated loopback server for mockupsDir,
// loads the target HTML file in headless Chrome via chromedp, records JS console
// errors, uncaught exceptions, viewport overflow metrics, and saves a hidden
// `.verify-*.png` screenshot inside mockupsDir.
func VerifySpecMockup(
	ctx context.Context,
	slug, mockupsDir, relFilename string,
	width, height int,
) (MockupCheckResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if width <= 0 {
		width = defaultMockupViewportWidth
	}
	if height <= 0 {
		height = defaultMockupViewportHeight
	}

	files, err := mockup.ListFiles(mockupsDir)
	if err != nil {
		return MockupCheckResult{}, fmt.Errorf("list mockups: %w", err)
	}
	rel, err := pickMockupFileForVerify(relFilename, files)
	if err != nil {
		return MockupCheckResult{}, err
	}

	srv, err := mockup.DefaultManager().Ensure(slug, mockupsDir)
	if err != nil {
		return MockupCheckResult{}, fmt.Errorf("start mockup preview server: %w", err)
	}
	srv.NotifyChange()
	targetURL := srv.FileURL(rel)

	out := MockupCheckResult{
		Slug: slug,
		File: rel,
		URL:  targetURL,
	}

	inspected, err := mockupInspectorFn(ctx, targetURL, defaultMockupVerifyWait, width, height)
	if err != nil {
		if isMissingBrowserErr(err) {
			out.BrowserAvailable = false
			out.Passed = false
			out.Hint = fmt.Sprintf("Headless browser unavailable (%v). Open %s manually or install Chrome/Chromium and set CHROME_PATH.", err, targetURL)
			return out, nil
		}
		return MockupCheckResult{}, err
	}

	out.BrowserAvailable = true
	out.ConsoleErrors = inspected.consoleErrors
	out.Exceptions = inspected.exceptions
	out.ViewportWidth = inspected.viewportWidth
	out.ViewportHeight = inspected.viewportHeight
	out.ScrollWidth = inspected.scrollWidth
	out.ClientWidth = inspected.clientWidth
	out.BodyHeight = inspected.bodyHeight
	out.TextLength = inspected.textLength
	out.HasHorizontalOverflow = inspected.clientWidth > 0 && inspected.scrollWidth > inspected.clientWidth

	if len(inspected.screenshot) > 0 {
		screenshotPath := filepath.Join(mockupsDir, ".verify-"+sanitizeMockupArtifactName(rel)+".png")
		if writeErr := os.WriteFile(screenshotPath, inspected.screenshot, 0o600); writeErr == nil {
			out.ScreenshotPath = screenshotPath
		}
	}
	if diffRes, diffErr := mockup.DiffAgainstBaseline(mockupsDir, rel, mockup.VisualDiffOptions{GenerateDiffPNG: true}); diffErr == nil {
		out.VisualDiff = &diffRes
	}

	var failures []string
	if len(out.ConsoleErrors) > 0 {
		failures = append(failures, fmt.Sprintf("%d JS console error(s)", len(out.ConsoleErrors)))
	}
	if len(out.Exceptions) > 0 {
		failures = append(failures, fmt.Sprintf("%d uncaught exception(s)", len(out.Exceptions)))
	}
	if out.HasHorizontalOverflow {
		failures = append(failures, fmt.Sprintf("horizontal overflow (scrollWidth=%d > clientWidth=%d)", out.ScrollWidth, out.ClientWidth))
	}
	if out.BodyHeight <= 0 && out.TextLength == 0 {
		failures = append(failures, "empty document body rendered (height=0, text=0)")
	}

	out.Passed = len(failures) == 0
	if !out.Passed {
		out.Hint = "Visual self-check detected: " + strings.Join(failures, "; ") + ". Fix the mockup and re-verify before approval."
	}
	return out, nil
}

// FormatMockupVerifySummary renders a human-readable verification report.
func FormatMockupVerifySummary(res MockupCheckResult) string {
	var b strings.Builder
	status := "PASS"
	if !res.BrowserAvailable {
		status = "SKIP (no headless Chrome)"
	} else if !res.Passed {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "Mockup self-check [%s] %s (%s)\n", status, res.File, res.URL)
	if !res.BrowserAvailable {
		if res.Hint != "" {
			fmt.Fprintf(&b, "  %s", res.Hint)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "  Viewport: %dx%d | Scroll/Client width: %d/%d | Body height: %.0fpx\n",
		res.ViewportWidth, res.ViewportHeight, res.ScrollWidth, res.ClientWidth, res.BodyHeight)
	fmt.Fprintf(&b, "  Console errors: %d | Uncaught exceptions: %d | Horizontal overflow: %v\n",
		len(res.ConsoleErrors), len(res.Exceptions), res.HasHorizontalOverflow)
	for _, msg := range res.ConsoleErrors {
		fmt.Fprintf(&b, "  [console.error] %s\n", msg)
	}
	for _, msg := range res.Exceptions {
		fmt.Fprintf(&b, "  [exception] %s\n", msg)
	}
	if res.ScreenshotPath != "" {
		fmt.Fprintf(&b, "  Screenshot artifact: %s\n", res.ScreenshotPath)
	}
	if res.Hint != "" {
		fmt.Fprintf(&b, "  %s\n", res.Hint)
	}
	return strings.TrimSpace(b.String())
}

func pickMockupFileForVerify(requested string, existing []string) (string, error) {
	if strings.TrimSpace(requested) != "" {
		return cleanMockupRelPath(requested)
	}
	for _, f := range existing {
		if strings.EqualFold(f, "index.html") || strings.EqualFold(f, "index.htm") {
			return f, nil
		}
	}
	for _, f := range existing {
		ext := strings.ToLower(filepath.Ext(f))
		if ext == ".html" || ext == ".htm" {
			return f, nil
		}
	}
	if len(existing) == 0 {
		return "", fmt.Errorf("no HTML mockup files found to verify")
	}
	return "", fmt.Errorf("no .html/.htm mockup file found (found: %s)", strings.Join(existing, ", "))
}

func sanitizeMockupArtifactName(rel string) string {
	replacer := strings.NewReplacer("/", "_", "\\", "_", "..", "_")
	name := replacer.Replace(rel)
	if name == "" {
		return "index.html"
	}
	return name
}

func isMissingBrowserErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, missingChromeHint) ||
		strings.Contains(msg, "executable file not found") ||
		strings.Contains(msg, "no Chrome")
}

func inspectMockupURLChromedp(
	ctx context.Context,
	targetURL string,
	wait time.Duration,
	width, height int,
) (inspectedPage, error) {
	if err := ctx.Err(); err != nil {
		return inspectedPage{}, err
	}
	if err := validateBrowserURL(targetURL); err != nil {
		return inspectedPage{}, err
	}
	bctx, err := acquireBrowser()
	if err != nil {
		return inspectedPage{}, browserErr(err)
	}

	tabCtx, cancelTab := chromedp.NewContext(bctx)
	defer cancelTab()

	runCtx, cancelRun := context.WithTimeout(tabCtx, 25*time.Second)
	defer cancelRun()
	go func() {
		select {
		case <-ctx.Done():
			cancelRun()
		case <-runCtx.Done():
		}
	}()

	var (
		mu            sync.Mutex
		consoleErrors []string
		exceptions    []string
	)
	chromedp.ListenTarget(runCtx, func(ev interface{}) {
		switch e := ev.(type) {
		case *runtime.EventConsoleAPICalled:
			if e.Type != runtime.APITypeError {
				return
			}
			var parts []string
			for _, arg := range e.Args {
				if arg == nil {
					continue
				}
				switch {
				case arg.Description != "":
					parts = append(parts, arg.Description)
				case len(arg.Value) > 0:
					parts = append(parts, string(arg.Value))
				}
			}
			msg := strings.TrimSpace(strings.Join(parts, " "))
			if msg == "" {
				msg = "console.error invoked"
			}
			mu.Lock()
			consoleErrors = append(consoleErrors, msg)
			mu.Unlock()
		case *runtime.EventExceptionThrown:
			msg := "uncaught exception"
			if e.ExceptionDetails != nil {
				msg = e.ExceptionDetails.Error()
			}
			mu.Lock()
			exceptions = append(exceptions, msg)
			mu.Unlock()
		}
	})

	type domMetrics struct {
		ViewportWidth  int     `json:"viewportWidth"`
		ViewportHeight int     `json:"viewportHeight"`
		ScrollWidth    int     `json:"scrollWidth"`
		ClientWidth    int     `json:"clientWidth"`
		BodyHeight     float64 `json:"bodyHeight"`
		TextLength     int     `json:"textLength"`
	}
	var metrics domMetrics
	var screenshot []byte

	const evalJS = `(() => ({
		viewportWidth: window.innerWidth || 0,
		viewportHeight: window.innerHeight || 0,
		scrollWidth: document.documentElement ? document.documentElement.scrollWidth : 0,
		clientWidth: document.documentElement ? document.documentElement.clientWidth : 0,
		bodyHeight: document.body ? document.body.getBoundingClientRect().height : 0,
		textLength: document.body ? (document.body.innerText || "").trim().length : 0
	}))()`

	actions := []chromedp.Action{
		chromedp.EmulateViewport(int64(width), int64(height)),
		chromedp.Navigate(targetURL),
		chromedp.Sleep(wait),
		chromedp.Evaluate(evalJS, &metrics),
		chromedp.FullScreenshot(&screenshot, 90),
	}
	if err := chromedp.Run(runCtx, actions...); err != nil {
		return inspectedPage{}, browserErr(err)
	}

	mu.Lock()
	defer mu.Unlock()
	return inspectedPage{
		consoleErrors:  consoleErrors,
		exceptions:     exceptions,
		viewportWidth:  metrics.ViewportWidth,
		viewportHeight: metrics.ViewportHeight,
		scrollWidth:    metrics.ScrollWidth,
		clientWidth:    metrics.ClientWidth,
		bodyHeight:     metrics.BodyHeight,
		textLength:     metrics.TextLength,
		screenshot:     screenshot,
	}, nil
}
