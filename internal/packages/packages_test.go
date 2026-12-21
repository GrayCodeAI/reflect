package packages

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

func makePkg(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestInstallLocalAndList(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	src := makePkg(t, map[string]string{
		"package.json":           `{"name":"my-pkg","version":"1.0.0","skills":["skills/review"]}`,
		"skills/review/SKILL.md": "---\nname: review\ndescription: Review\n---\nBody.\n",
	})
	got, err := Install(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "my-pkg" || got.Version != "1.0.0" || got.Dir != filepath.Join(storage.ConfigDir(), "packages", "my-pkg") {
		t.Fatalf("installed = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(got.Dir, "skills", "review", "SKILL.md")); err != nil {
		t.Fatalf("skill file missing: %v", err)
	}
	list, err := List()
	if err != nil || len(list) != 1 || list[0].Name != "my-pkg" {
		t.Fatalf("list = %+v err=%v", list, err)
	}
}

func TestInstallRejectsInvalidManifest(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	src := makePkg(t, map[string]string{"package.json": `{"description":"no name"}`})
	if _, err := Install(context.Background(), src); err == nil {
		t.Fatal("expected error for nameless package")
	}
	src2 := makePkg(t, map[string]string{"package.json": `not json`})
	if _, err := Install(context.Background(), src2); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestUninstall(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	src := makePkg(t, map[string]string{"package.json": `{"name":"gone"}`})
	if _, err := Install(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	if err := Uninstall("gone"); err != nil {
		t.Fatal(err)
	}
	if list, _ := List(); len(list) != 0 {
		t.Fatalf("expected empty list after uninstall, got %+v", list)
	}
	if err := Uninstall(""); err == nil {
		t.Fatal("expected error for empty name")
	}
}

func TestLinkExposesContents(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	src := makePkg(t, map[string]string{
		"package.json":              `{"name":"bundle","extensions":["exts/my-ext"],"skills":["skills/review"],"prompts":["prompts/review.md"],"themes":["themes/dark.json"]}`,
		"exts/my-ext/manifest.json": `{"name":"my-ext"}`,
		"skills/review/SKILL.md":    "---\nname: review\ndescription: Review\n---\nBody.\n",
		"prompts/review.md":         "Review $1",
		"themes/dark.json":          `{"name":"dark","isDark":true}`,
	})
	p, err := Install(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Link(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		filepath.Join(cfg, "extensions", "my-ext", "manifest.json"),
		filepath.Join(cfg, "skills", "review", "SKILL.md"),
		filepath.Join(cfg, "prompts", "review.md"),
		filepath.Join(cfg, "themes", "dark.json"),
	} {
		if _, err := os.Stat(want); err != nil {
			t.Fatalf("linked path %s missing: %v", want, err)
		}
	}
	// Package.json must round-trip through List.
	list, err := List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(mustRead(t, filepath.Join(p.Dir, "package.json"))), &m); err != nil {
		t.Fatal(err)
	}
	if m["name"] != "bundle" {
		t.Fatalf("manifest = %v", m)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSanitizeName(t *testing.T) {
	for in, want := range map[string]string{
		"foo": "foo", "@scope/foo": "foo", "foo@1.0.0": "foo@1.0.0",
		"../evil": "evil", "a/b": "b", "": "", "..": "",
	} {
		if got := sanitizeName(in); got != want {
			t.Errorf("sanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInstallPreservesLocalSource(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	src := makePkg(t, map[string]string{
		"package.json": `{"name":"keepme","version":"2.0.0"}`,
		"payload.txt":  "do not delete",
	})
	p, err := Install(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(src, "package.json")); err != nil {
		t.Fatalf("local source was deleted by Install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.Dir, "payload.txt")); err != nil {
		t.Fatalf("installed payload missing: %v", err)
	}
}

func TestInstallFromLocalGitRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	// Build a real git repo holding a package.
	src := makePkg(t, map[string]string{
		"package.json": `{"name":"git-pkg","version":"1.2.3"}`,
		"data.txt":     "from git",
	})
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
		{"add", "-A"},
		{"commit", "-qm", "init"},
	} {
		c := exec.Command("git", args...)
		c.Dir = src
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	// Install from a file:// URL so resolveSource takes the git branch.
	got, err := Install(context.Background(), "file://"+src)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "git-pkg" || got.Version != "1.2.3" {
		t.Fatalf("installed = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(got.Dir, "data.txt")); err != nil {
		t.Fatalf("data.txt missing from installed git package: %v", err)
	}
	// The source repo must survive (it is not a temp dir).
	if _, err := os.Stat(filepath.Join(src, "package.json")); err != nil {
		t.Fatalf("git source was removed: %v", err)
	}
}

func TestInstallGitCloneFailure(t *testing.T) {
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	if _, err := Install(context.Background(), "https://example.invalid/nope.git"); err == nil {
		t.Fatal("expected error cloning a nonexistent repo")
	}
}

func TestInstallFromNpmPack(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm not installed")
	}
	cfg := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", cfg)
	// Fake npm on PATH: materializes a tarball whose extraction contains
	// package/package.json, so the npm path is exercised without network.
	shimDir := t.TempDir()
	fakeNpm := filepath.Join(shimDir, "npm")
	if err := os.WriteFile(fakeNpm, []byte("#!/bin/sh\n"+`set -e
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    --pack-destination) out="$2"; shift 2;;
    *) shift;;
  esac
done
mkdir -p "$out/pkg"
tar -czf "$out/fake-1.0.0.tgz" -C "$out/pkg" .
`+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The fake npm tarball lacks a package.json in the extraction root;
	// Install must fail rather than installing an empty package.
	if _, err := Install(context.Background(), "fake@1.0.0"); err == nil {
		t.Fatal("expected error for npm tarball without package.json")
	}
}

func TestResolveSourceEmptySpec(t *testing.T) {
	if _, _, err := resolveSource(context.Background(), ""); err == nil {
		t.Fatal("expected error for empty spec")
	}
	if _, _, err := resolveSource(context.Background(), "./nonexistent-path-xyz"); err == nil {
		t.Fatal("expected error for nonexistent local path")
	}
}
