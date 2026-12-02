package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBrowserDesktopWindow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test browser uses a POSIX shell")
	}
	dir := t.TempDir()
	capture := filepath.Join(dir, "arguments")
	t.Setenv("REFLECT_TEST_BROWSER_ARGS", capture)
	browser := filepath.Join(dir, "chromium")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$REFLECT_TEST_BROWSER_ARGS\"\n"
	if err := os.WriteFile(browser, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	path, err := desktopBrowser()
	if err != nil || path != browser {
		t.Fatalf("discover browser: %q %v", path, err)
	}
	const url = "http://127.0.0.1:12345/#pair=temporary"
	if err := runDesktopWindow(context.Background(), path, url); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	dir, found := strings.CutPrefix(lines[0], "--user-data-dir=")
	if !found || dir == "" || lines[len(lines)-1] != "--app="+url {
		t.Fatalf("desktop browser arguments: %q", lines)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary desktop profile remained: %v", err)
	}
}
