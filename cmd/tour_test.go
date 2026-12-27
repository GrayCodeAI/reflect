package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func tourSandbox(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is required for the offline tour")
	}
	scratch := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, scratch)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Cleanup(func() {
		if files, err := os.ReadDir(scratch); err != nil || len(files) != 0 {
			t.Errorf("tour left temporary files %v (read error %v)", files, err)
		}
	})
	return scratch
}

func TestTourCommand(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	tourSandbox(t)
	if err := os.WriteFile("welcome.txt", []byte("my own work"), 0o600); err != nil {
		t.Fatal(err)
	}
	groupRootCommands() // same registration path as Execute
	cmd, _, err := rootCmd.Find([]string{"tour"})
	if err != nil || cmd.Name() != "tour" || cmd.GroupID != groupCore {
		t.Fatalf("tour missing from core commands: %v", err)
	}
	if cmd.Args(cmd, []string{"some/path"}) == nil {
		t.Fatal("tour accepted a user path")
	}
	var out bytes.Buffer
	cmd.SetOut(&out)
	t.Cleanup(func() { cmd.SetOut(nil) })
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"diff --git a/welcome.txt b/welcome.txt", "-Welcome, team!", "+Welcome, explorers!", "Verified byte for byte", "Ctrl+C", "/config", "/hunks", "reflect verify"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
	if content, err := os.ReadFile("welcome.txt"); err != nil || string(content) != "my own work" {
		t.Fatalf("working file changed to %q (%v)", content, err)
	}
	if files, err := os.ReadDir(work); err != nil || len(files) != 1 {
		t.Fatalf("unexpected project files %v (%v)", files, err)
	}
}

func TestTourRejectsRealEdit(t *testing.T) {
	dir := t.TempDir()
	tourSandbox(t)
	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(gitConfig, []byte("[core]\n\tautocrlf = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	patch, err := tourDemo(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(patch, "@@ -1 +1 @@") {
		t.Fatalf("expected a one-line diff, got %q", patch)
	}
	b, err := os.ReadFile(filepath.Join(dir, "project", "welcome.txt"))
	if err != nil || string(b) != "Welcome, team!\n" {
		t.Fatalf("restored file %q (%v)", b, err)
	}
}

func TestTourStopsSafely(t *testing.T) {
	scratch := tourSandbox(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if patch, err := runTour(ctx); !errors.Is(err, context.Canceled) || patch != "" {
		t.Fatalf("cancelled tour returned %q, %v", patch, err)
	}
	t.Chdir(scratch)
	if patch, err := runTour(t.Context()); err == nil || !strings.Contains(err.Error(), "outside the current directory") || patch != "" {
		t.Fatalf("tour used the working directory for scratch files: %q, %v", patch, err)
	}
	t.Setenv("GIT_DIR", "elsewhere")
	if patch, err := runTour(t.Context()); err == nil || !strings.Contains(err.Error(), "GIT_DIR") || patch != "" {
		t.Fatalf("tour allowed a Git redirect: %q, %v", patch, err)
	}
	t.Setenv("PATH", "")
	if patch, err := runTour(t.Context()); err == nil || !strings.Contains(err.Error(), "install Git") || patch != "" {
		t.Fatalf("missing Git returned %q, %v", patch, err)
	}
}
