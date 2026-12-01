package testaudit

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// GitHub's generated source tarballs honour export-ignore from .gitattributes,
// and tarball-based scanners (OpenSSF Scorecard) read workflow files from
// those archives. Marking .github/ as export-ignore therefore drops every
// workflow, making SAST, Token-Permissions, Pinned-Dependencies and
// Dangerous-Workflow see zero workflows and score 0 or inconclusive.
//
// `git check-attr` does not resolve directory patterns the way archive
// generation does, so this test inspects a real `git archive HEAD`.
func TestSourceArchivesIncludeCI(t *testing.T) {
	root := repoRoot(t)

	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		t.Skip("not a git checkout")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	var buf bytes.Buffer
	cmd := exec.Command("git", "-C", root, "archive", "--format=tar.gz", "HEAD")
	cmd.Stdout = &buf
	if err := cmd.Run(); err != nil {
		t.Fatalf("git archive HEAD: %v", err)
	}

	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar reader: %v", err)
		}
		if hdr.Name == ".github/workflows/ci.yml" {
			return
		}
	}

	t.Fatal(".github/workflows/ci.yml is missing from `git archive HEAD`; " +
		"an export-ignore rule in .gitattributes hides CI configuration from " +
		"source archives and tarball-based scanners")
}
