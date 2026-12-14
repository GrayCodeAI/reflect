package tool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GrayCodeAI/reflect/internal/mockup"
)

func TestSpecMockupVerifySuccessOverflowErrorsAndMissingChrome(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	slug := "visual-check-spec"
	mockupsDir := filepath.Join(repo, ".reflect", "specs", slug, "mockups")
	if err := os.MkdirAll(mockupsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	html := `<!doctype html><html><body><h1>Demo App</h1><button>Launch</button></body></html>`
	if err := os.WriteFile(filepath.Join(mockupsDir, "index.html"), []byte(html), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mockup.DefaultManager().Stop(slug) })

	origInspector := mockupInspectorFn
	t.Cleanup(func() { mockupInspectorFn = origInspector })

	// 1. Clean render passes, serves loopback 200 HTML, writes hidden .verify-*.png
	// without showing up in mockup.ListFiles.
	mockupInspectorFn = func(_ context.Context, targetURL string, _ time.Duration, width, height int) (inspectedPage, error) {
		resp, getErr := http.Get(targetURL) // #nosec G107 -- local loopback server created by VerifySpecMockup
		if getErr != nil {
			return inspectedPage{}, getErr
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("mockup URL %s status=%d, want 200", targetURL, resp.StatusCode)
		}
		return inspectedPage{
			viewportWidth:  width,
			viewportHeight: height,
			scrollWidth:    width,
			clientWidth:    width,
			bodyHeight:     420,
			textLength:     16,
			screenshot:     []byte{0x89, 0x50, 0x4e, 0x47},
		}, nil
	}

	ctx := WithToolContext(context.Background(), &ToolContext{
		SpecSlugGet: func() string { return slug },
	})
	rawOut, err := (SpecMockupTool{}).Execute(ctx, json.RawMessage(`{"action":"verify"}`))
	if err != nil {
		t.Fatalf("SpecMockup verify: %v", err)
	}
	var passRes MockupCheckResult
	if err := json.Unmarshal([]byte(rawOut), &passRes); err != nil {
		t.Fatalf("unmarshal verify result: %v (%s)", err, rawOut)
	}
	if !passRes.Passed || !passRes.BrowserAvailable {
		t.Fatalf("expected clean pass, got %+v", passRes)
	}
	if passRes.ScreenshotPath == "" || !strings.HasPrefix(filepath.Base(passRes.ScreenshotPath), ".verify-") {
		t.Fatalf("expected hidden .verify-* screenshot path, got %q", passRes.ScreenshotPath)
	}
	if _, statErr := os.Stat(passRes.ScreenshotPath); statErr != nil {
		t.Fatalf("expected screenshot file on disk: %v", statErr)
	}
	listed, err := mockup.ListFiles(mockupsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0] != "index.html" {
		t.Fatalf("ListFiles should skip hidden verify screenshot, got %v", listed)
	}

	// 2. Console error + overflow fails Passed with actionable Hint.
	mockupInspectorFn = func(_ context.Context, _ string, _ time.Duration, width, height int) (inspectedPage, error) {
		return inspectedPage{
			consoleErrors:  []string{"TypeError: cannot read x"},
			exceptions:     []string{"Uncaught ReferenceError: foo"},
			viewportWidth:  width,
			viewportHeight: height,
			scrollWidth:    1600,
			clientWidth:    width,
			bodyHeight:     300,
			textLength:     10,
		}, nil
	}
	rawFail, err := (SpecMockupTool{}).Execute(ctx, json.RawMessage(`{"action":"verify","filename":"index.html"}`))
	if err != nil {
		t.Fatalf("SpecMockup verify failure case returned err: %v", err)
	}
	var failRes MockupCheckResult
	_ = json.Unmarshal([]byte(rawFail), &failRes)
	if failRes.Passed || !failRes.HasHorizontalOverflow || len(failRes.ConsoleErrors) != 1 || len(failRes.Exceptions) != 1 {
		t.Fatalf("expected failed verify with overflow/errors, got %+v", failRes)
	}

	// 3. Missing Chrome degrades gracefully without failing tool execution.
	mockupInspectorFn = func(_ context.Context, _ string, _ time.Duration, _, _ int) (inspectedPage, error) {
		return inspectedPage{}, errors.New(missingChromeHint)
	}
	rawSkip, err := (SpecMockupTool{}).Execute(ctx, json.RawMessage(`{"action":"verify"}`))
	if err != nil {
		t.Fatalf("expected graceful missing-browser result, got err: %v", err)
	}
	var skipRes MockupCheckResult
	_ = json.Unmarshal([]byte(rawSkip), &skipRes)
	if skipRes.BrowserAvailable || skipRes.Passed || !strings.Contains(skipRes.Hint, "CHROME_PATH") {
		t.Fatalf("unexpected missing-browser result: %+v", skipRes)
	}
}
