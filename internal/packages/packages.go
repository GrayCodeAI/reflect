// Package packages implements Pi-style package distribution: a bundle of
// extensions, skills, prompt templates, and themes, installed from a
// local path, a git URL, or an npm package into
// ~/.reflect/packages/<name>/. Installed packages are discovered by the
// extension runtime, skill provider, template loader, and theme loader
// through their ordinary directories.
package packages

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// maxExtractedFileBytes bounds a single file extracted from an npm tarball
// so a malicious or corrupt archive cannot exhaust disk via decompression.
const maxExtractedFileBytes = 256 << 20 // 256 MiB

// Manifest declares what a package contains. Installed packages expose
// their contents through the standard user directories, so discovery
// needs no package-specific code.
type Manifest struct {
	Name        string   `json:"name"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Extensions  []string `json:"extensions,omitempty"` // subdirectories under the package root
	Skills      []string `json:"skills,omitempty"`     // subdirectories containing SKILL.md
	Prompts     []string `json:"prompts,omitempty"`    // .md prompt template files
	Themes      []string `json:"themes,omitempty"`     // .json theme files
	// Binaries are host tools installed under ~/.reflect/packages/<name>/bin
	// and exposed via the package's own bin entry (not PATH by default).
	Binaries []string `json:"binaries,omitempty"`
}

// InstalledPackage is one package on disk.
type InstalledPackage struct {
	Name     string
	Version  string
	Dir      string
	Manifest Manifest
}

// Root returns the packages install root.
func Root() string { return filepath.Join(storage.ConfigDir(), "packages") }

// Install installs a package from a local directory, a git URL
// (https://...), or an npm specifier (name@version) into Root().
// Existing installs are replaced atomically via a staging directory.
func Install(ctx context.Context, spec string) (InstalledPackage, error) {
	if strings.TrimSpace(spec) == "" {
		return InstalledPackage{}, errors.New("package spec is required")
	}
	dest, done, err := resolveSource(ctx, spec)
	if err != nil {
		return InstalledPackage{}, err
	}
	defer done()
	manifestPath := filepath.Join(dest, "package.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return InstalledPackage{}, fmt.Errorf("package %q has no package.json: %w", spec, err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return InstalledPackage{}, fmt.Errorf("package %q: invalid package.json: %w", spec, err)
	}
	if m.Name == "" {
		return InstalledPackage{}, errors.New("package.json requires a name")
	}
	if err := validateManifest(m); err != nil {
		return InstalledPackage{}, err
	}
	target := filepath.Join(Root(), sanitizeName(m.Name))
	staging := target + ".staging"
	if err := os.RemoveAll(staging); err != nil {
		return InstalledPackage{}, err
	}
	if err := copyTree(dest, staging); err != nil {
		_ = os.RemoveAll(staging)
		return InstalledPackage{}, err
	}
	if err := os.RemoveAll(target); err != nil {
		_ = os.RemoveAll(staging)
		return InstalledPackage{}, err
	}
	if err := os.Rename(staging, target); err != nil {
		_ = os.RemoveAll(staging)
		return InstalledPackage{}, err
	}
	return InstalledPackage{Name: m.Name, Version: m.Version, Dir: target, Manifest: m}, nil
}

func sanitizeName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "@")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return ""
	}
	return name
}

func validateManifest(m Manifest) error {
	if m.Name == "" {
		return errors.New("package manifest requires a name")
	}
	if sanitizeName(m.Name) == "" {
		return fmt.Errorf("invalid package name %q", m.Name)
	}
	return nil
}

// resolveSource returns the directory holding package.json and a function that
// removes what was downloaded for it. A local directory stays: it is the
// user's.
func resolveSource(ctx context.Context, spec string) (source string, done func(), err error) {
	done = func() {}
	if strings.TrimSpace(spec) == "" {
		return "", done, errors.New("package spec is empty")
	}
	if info, err := os.Stat(spec); err == nil && info.IsDir() {
		return spec, done, nil
	}
	download, err := os.MkdirTemp("", "reflect-pkg-*")
	if err != nil {
		return "", done, err
	}
	done = func() { _ = os.RemoveAll(download) }
	defer func() {
		if err != nil {
			done()
		}
	}()
	// Git source: URLs, git@ SSH specs, git: prefixed specs, and local paths
	// ending in .git.
	if strings.HasPrefix(spec, "http://") || strings.HasPrefix(spec, "https://") ||
		strings.HasPrefix(spec, "git://") || strings.HasPrefix(spec, "git@") ||
		strings.HasPrefix(spec, "git:") || strings.HasSuffix(spec, ".git") {
		c := exec.CommandContext(ctx, "git", "clone", "--depth", "1", "--", spec, download) // #nosec G204 -- spec is a user-supplied URL, cloned into a fresh temp dir
		if out, err := c.CombinedOutput(); err != nil {
			return "", done, fmt.Errorf("git clone %q failed: %w: %s", spec, err, strings.TrimSpace(string(out)))
		}
		return download, done, nil
	}
	// npm specifier: pack then extract the tarball.
	packDir := filepath.Join(download, "pack")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		return "", done, err
	}
	c := exec.CommandContext(ctx, "npm", "pack", "--pack-destination", packDir, "--", spec) // #nosec G204 -- spec is a user-supplied npm specifier
	c.Env = append(os.Environ(), "npm_config_cache="+filepath.Join(download, ".npm-cache"))
	if out, err := c.CombinedOutput(); err != nil {
		return "", done, fmt.Errorf("npm pack %q failed: %w: %s", spec, err, strings.TrimSpace(string(out)))
	}
	entries, err := os.ReadDir(packDir)
	if err != nil {
		return "", done, err
	}
	var tgz string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tgz") {
			tgz = filepath.Join(packDir, e.Name())
		}
	}
	if tgz == "" {
		return "", done, fmt.Errorf("npm pack %q produced no tarball", spec)
	}
	extractDir := filepath.Join(download, "extract")
	if err := extractTarGz(tgz, extractDir); err != nil {
		return "", done, err
	}
	// npm tarballs nest under package/.
	if info, err := os.Stat(filepath.Join(extractDir, "package")); err == nil && info.IsDir() {
		return filepath.Join(extractDir, "package"), done, nil
	}
	return extractDir, done, nil
}

func extractTarGz(path, dest string) error {
	f, err := os.Open(path) // #nosec G304 -- path is a freshly downloaded tarball in a temp dir
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dest, hdr.Name)
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(os.PathSeparator)) {
			return fmt.Errorf("tarball entry escapes destination: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) // #nosec G304 -- confined by prefix check above
			if err != nil {
				return err
			}
			// Cap each extracted file to guard against decompression bombs.
			if _, err := io.Copy(out, io.LimitReader(tr, maxExtractedFileBytes+1)); err != nil {
				_ = out.Close()
				return err
			}
			_ = out.Close()
		}
	}
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path) // #nosec G304 -- source tree is user-supplied
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path) // #nosec G304 -- source tree is user-supplied
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

// Uninstall removes an installed package.
func Uninstall(name string) error {
	target := filepath.Join(Root(), sanitizeName(name))
	if target == filepath.Join(Root(), "") || target == Root() {
		return fmt.Errorf("invalid package name %q", name)
	}
	return os.RemoveAll(target)
}

// List returns installed packages.
func List() ([]InstalledPackage, error) {
	entries, err := os.ReadDir(Root())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []InstalledPackage
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(Root(), e.Name())
		data, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if err != nil {
			continue
		}
		var m Manifest
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		out = append(out, InstalledPackage{Name: m.Name, Version: m.Version, Dir: dir, Manifest: m})
	}
	return out, nil
}

// Link exposes a package's declared contents into the standard discovery
// directories by symlinking them. This is the bridge between package
// installation and the existing extension/skill/template/theme loaders.
// Whatever cannot be linked is reported, and the rest is linked.
func (p InstalledPackage) Link() error {
	m := p.Manifest
	if m.Name == "" {
		return errors.New("package has no name")
	}
	var errs []error
	for _, kind := range []struct {
		dir     string // under ~/.reflect
		entries []string
	}{
		{"extensions", m.Extensions},
		{"skills", m.Skills},
		{"prompts", m.Prompts},
		{"themes", m.Themes},
	} {
		for _, rel := range kind.entries {
			dst := filepath.Join(storage.ConfigDir(), kind.dir, filepath.Base(rel))
			errs = append(errs, linkEntry(filepath.Join(p.Dir, rel), dst))
		}
	}
	return errors.Join(errs...)
}

// linkEntry links dst to src. It replaces a link into the packages directory,
// which an earlier install left there, but nothing the user made.
func linkEntry(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		target, _ := os.Readlink(dst)
		if !strings.HasPrefix(target, Root()+string(os.PathSeparator)) {
			return fmt.Errorf("%s is your own and was kept; rename it to use the package's", dst)
		}
		if err := os.Remove(dst); err != nil {
			return err
		}
	}
	return os.Symlink(src, dst)
}
