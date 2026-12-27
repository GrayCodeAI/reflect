package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/testrunner"
)

func TestRunWorkspaceChecksDetectsGoProject(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not on PATH")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/checktest\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package checktest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Discover and execute in the same directory, as the CLI does.
	t.Chdir(dir)

	checks, err := testrunner.Detect(".")
	if err != nil {
		t.Fatal(err)
	}
	results := checkWorkspace(t.Context(), checks)
	if len(results) == 0 {
		t.Fatal("expected at least one discovered check for a Go project")
	}
	found := false
	for _, r := range results {
		if r.Name == "Go tests" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a 'Go tests' check, got %+v", results)
	}
}

func TestRunWorkspaceChecksEmptyDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	// An empty dir has no detected runner; Detect returns no checks.
	checks, err := testrunner.Detect(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range checkWorkspace(t.Context(), checks) {
		if r.Err != nil {
			t.Fatalf("unexpected error in empty dir: %v", r.Err)
		}
	}
}

func TestVerifyReportsSkippedProjectChecks(t *testing.T) {
	t.Chdir(t.TempDir())
	withTempState(t, func(_ string) {
		out, err := runRoot("verify")
		if err != nil || !strings.Contains(out, "project checks: no runners discovered") {
			t.Fatalf("verify = %v %s", err, out)
		}
	})
}

func TestVerifyCommandBlocksUntrustedScripts(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
	if err := os.WriteFile("package.json", []byte(`{"scripts":{"test":"echo ran > marker"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	withTempState(t, func(_ string) {
		out, err := runRoot("verify")
		if err == nil || !strings.Contains(err.Error(), "trust add") || !strings.Contains(out, "security event log") {
			t.Fatalf("verify = %v %s", err, out)
		}
		if _, err := os.Stat("marker"); !os.IsNotExist(err) {
			t.Fatalf("untrusted script ran: %v", err)
		}
	})
}

func TestWorkspaceChecksPreserveFailureEvidence(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	check := testrunner.Check{ID: "project.test", Name: "example", Kind: testrunner.KindTest, Command: []string{"sh", "-c", "echo 'not ok 1 - parser expected 2'; echo 'password=fakeSecret' >&2; exit 7"}}
	r := checkWorkspace(t.Context(), []testrunner.Check{check})
	if len(r) != 1 || r[0].Err == nil {
		t.Fatalf("missing failure: %+v", r)
	}
	text := r[0].Err.Error()
	if !strings.Contains(text, "exited 7") || !strings.Contains(text, "parser expected 2") || strings.Contains(text, "fakeSecret") {
		t.Fatalf("error=%s", text)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if len(checkWorkspace(ctx, []testrunner.Check{check})) != 0 {
		t.Fatal("started after cancellation")
	}
}
