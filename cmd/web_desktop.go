package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

func desktopBrowser() (string, error) {
	names := []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"}
	switch runtime.GOOS {
	case "darwin":
		apps := []string{"Google Chrome", "Chromium", "Microsoft Edge"}
		dirs := []string{"/Applications"}
		if home, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, filepath.Join(home, "Applications"))
		}
		for _, dir := range dirs {
			for _, app := range apps {
				names = append(names, filepath.Join(dir, app+".app", "Contents", "MacOS", app))
			}
		}
	case "windows":
		names = []string{"chrome.exe", "msedge.exe", "chromium.exe"}
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if dir := os.Getenv(env); filepath.IsAbs(dir) {
				names = append(names, filepath.Join(dir, "Google", "Chrome", "Application", "chrome.exe"),
					filepath.Join(dir, "Microsoft", "Edge", "Application", "msedge.exe"),
					filepath.Join(dir, "Chromium", "Application", "chrome.exe"))
			}
		}
	}
	for _, name := range names {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("desktop mode requires Chrome, Chromium or Edge; use reflect web --open to launch the default browser")
}

func runDesktopWindow(ctx context.Context, browser, url string) error {
	// Chromium returns immediately when it can reuse an existing process.
	// A private, per-launch profile gives this window its own process lifetime
	// and keeps Reflect credentials out of the normal browsing profile.
	dir, err := os.MkdirTemp("", "reflect-desktop-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	app := exec.CommandContext(ctx, browser, "--user-data-dir="+dir, "--no-first-run", "--no-default-browser-check", "--disable-background-mode", "--app="+url) // #nosec G204 -- known browser executable and a generated loopback URL; no shell
	app.WaitDelay = 3 * time.Second
	if err := app.Run(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("desktop browser exited: %w", err)
	}
	return nil
}
