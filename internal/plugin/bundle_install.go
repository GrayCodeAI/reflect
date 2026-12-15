package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/GrayCodeAI/reflect/internal/installtxn"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

const (
	maxSkillBundleBytes              = 10 << 20 // 10 MiB cap per skill archive
	maxSigstoreBundleBytes           = 1 << 20  // 1 MiB cap per Sigstore Cosign bundle
	defaultSkillCosignIdentityRegexp = `^https://github\.com/GrayCodeAI/graycode-skills/\.github/workflows/publish-registry\.yml@refs/heads/main$`
	defaultSkillCosignOIDCIssuer     = "https://token.actions.githubusercontent.com"
)

// runCosignVerify is a package-private test seam around `cosign verify-blob`.
var runCosignVerify = defaultRunCosignVerify

// lookPathCosign is a package-private test seam around exec.LookPath("cosign").
var lookPathCosign = func() (string, error) { return exec.LookPath("cosign") }

// ParseSkillPin splits a `<name>@<version>` pin specifier. Returns pinned=false
// for plain repo slugs (`owner/repo`) or unpinned names.
func ParseSkillPin(spec string) (name, version string, pinned bool) {
	spec = strings.TrimSpace(spec)
	if strings.Contains(spec, "/") {
		return "", "", false
	}
	idx := strings.LastIndex(spec, "@")
	if idx <= 0 || idx >= len(spec)-1 {
		return "", "", false
	}
	return strings.TrimSpace(spec[:idx]), strings.TrimSpace(spec[idx+1:]), true
}

// InstallPinned downloads, SHA-256 verifies, security-scans, and atomically
// installs a version-pinned community skill bundle (`<name>@<version>`) from
// the registry index.
func (rc *RegistryClient) InstallPinned(spec, scope string) (string, error) {
	name, version, ok := ParseSkillPin(spec)
	if !ok {
		return "", fmt.Errorf("invalid pinned skill spec %q (want <name>@<version>)", spec)
	}
	entry, err := rc.Info(name)
	if err != nil {
		return "", err
	}

	var pin SkillVersionPin
	if entry.Versions != nil {
		if found, exists := entry.Versions[version]; exists {
			pin = found
		}
	}
	if pin.Bundle == nil || pin.Bundle.URL == "" {
		if entry.Version == version && entry.Bundle != nil && entry.Bundle.URL != "" {
			pin = SkillVersionPin{
				Ref:           entry.Ref,
				Commit:        entry.Commit,
				TreeSHA256:    entry.TreeSHA256,
				SkillMDSHA256: entry.SkillMDSHA256,
				Bundle:        entry.Bundle,
			}
		} else {
			return "", fmt.Errorf("skill %q version %q not found in registry", name, version)
		}
	}

	raw, err := rc.fetchBundleBytes(pin.Bundle.URL)
	if err != nil {
		return "", err
	}
	actualBundleSHA := sha256HexBytes(raw)
	if pin.Bundle.SHA256 != "" && !strings.EqualFold(actualBundleSHA, pin.Bundle.SHA256) {
		return "", fmt.Errorf("skill %s@%s bundle digest mismatch: got %s, want %s",
			name, version, actualBundleSHA, pin.Bundle.SHA256)
	}
	cosignVerified, err := rc.verifyBundleCosign(raw, pin.Bundle.SigstoreBundleURL)
	if err != nil {
		return "", fmt.Errorf("skill %s@%s signature verification failed: %w", name, version, err)
	}

	files, treeSHA, skillMDSHA, err := unpackAndVerifyBundle(raw)
	if err != nil {
		return "", fmt.Errorf("verify bundle %s@%s: %w", name, version, err)
	}
	if pin.TreeSHA256 != "" && !strings.EqualFold(treeSHA, pin.TreeSHA256) {
		return "", fmt.Errorf("skill %s@%s tree digest mismatch: got %s, want %s",
			name, version, treeSHA, pin.TreeSHA256)
	}
	if pin.SkillMDSHA256 != "" && !strings.EqualFold(skillMDSHA, pin.SkillMDSHA256) {
		return "", fmt.Errorf("skill %s@%s SKILL.md digest mismatch: got %s, want %s",
			name, version, skillMDSHA, pin.SkillMDSHA256)
	}

	skillMDContent := string(files["SKILL.md"])
	findings := auditContent(name+"/SKILL.md", skillMDContent)
	for _, f := range findings {
		if f.Severity == SeverityCritical {
			skillMDContent = StripDangerousChars(skillMDContent)
			break
		}
	}
	scan := ScanThreats(skillMDContent)
	if scan.Blocked {
		return "", fmt.Errorf("refused to install pinned skill %s@%s: security score below threshold", name, version)
	}

	var destBase string
	if scope == "user" {
		destBase = filepath.Join(storage.StateDir(), "skills")
	} else {
		destBase = filepath.Join(storage.ProjectStateDir("."), "skills")
	}
	unlock, err := installtxn.Lock(destBase)
	if err != nil {
		return "", fmt.Errorf("lock skill dir: %w", err)
	}
	defer unlock()

	staged, cleanup, err := installtxn.StageDir(destBase)
	if err != nil {
		return "", fmt.Errorf("stage skill bundle: %w", err)
	}
	defer cleanup()

	if err := writeStagedBundle(staged, files, skillMDContent); err != nil {
		return "", err
	}
	installedTreeSHA, err := computeSkillTreeSHA256(staged)
	if err != nil {
		return "", fmt.Errorf("hash staged skill tree: %w", err)
	}

	destDir := filepath.Join(destBase, sanitizeName(name))
	if err := installtxn.CommitDir(destDir, staged, func() error {
		lock, lockErr := LoadSkillsLock(scope)
		if lockErr != nil {
			return fmt.Errorf("load skills lock: %w", lockErr)
		}
		lock.Set(name, SkillsLockEntry{
			Source:       entry.Repo,
			SourceType:   "bundle",
			SkillPath:    entry.Path,
			Version:      version,
			Ref:          pin.Ref,
			Commit:       pin.Commit,
			BundleSHA256: actualBundleSHA,
			TreeSHA256:   installedTreeSHA,
			ComputedHash: HashSkillContent([]byte(skillMDContent)),
		})
		return lock.Save(scope)
	}); err != nil {
		return "", fmt.Errorf("commit pinned skill %s@%s: %w", name, version, err)
	}

	sigNote := ""
	if cosignVerified {
		sigNote = ", cosign verified"
	}
	return fmt.Sprintf("Installed verified pinned skill %s@%s (sha256: %s%s)", name, version, actualBundleSHA[:12], sigNote), nil
}

func writeStagedBundle(staged string, files map[string][]byte, skillMDContent string) error {
	if err := os.MkdirAll(staged, 0o750); err != nil {
		return fmt.Errorf("create skill staging dir: %w", err)
	}
	root, err := os.OpenRoot(staged)
	if err != nil {
		return fmt.Errorf("open skill staging root: %w", err)
	}
	defer func() { _ = root.Close() }()

	cleanStaged := filepath.Clean(staged) + string(os.PathSeparator)
	for rel, data := range files {
		if strings.Contains(rel, "..") {
			return fmt.Errorf("unsafe skill bundle path %q", rel)
		}
		localRel := filepath.FromSlash(rel)
		if !filepath.IsLocal(localRel) || strings.Contains(localRel, "..") {
			return fmt.Errorf("unsafe skill bundle path %q", rel)
		}
		target := filepath.Join(staged, localRel)
		if !strings.HasPrefix(filepath.Clean(target), cleanStaged) {
			return fmt.Errorf("unsafe skill bundle path %q escapes staging directory", rel)
		}
		if dir := filepath.Dir(localRel); dir != "." {
			if err := root.MkdirAll(dir, 0o750); err != nil {
				return fmt.Errorf("create skill subdir: %w", err)
			}
		}
		if rel == "SKILL.md" {
			data = []byte(skillMDContent)
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(rel, "scripts/") {
			mode = 0o700
		}
		if err := root.WriteFile(localRel, data, mode); err != nil {
			return fmt.Errorf("write %s: %w", rel, err)
		}
	}
	return nil
}

func (rc *RegistryClient) fetchBundleBytes(bundleURL string) ([]byte, error) {
	return rc.fetchBoundedBytes(bundleURL, maxSkillBundleBytes)
}

func (rc *RegistryClient) fetchBoundedBytes(rawURL string, limit int64) ([]byte, error) {
	if localPath, ok := localIndexPath(rawURL); ok {
		f, err := os.Open(localPath) // #nosec G304 -- local file:// path selected by local test/index config
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		return io.ReadAll(io.LimitReader(f, limit))
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build bundle request: %w", err)
	}
	resp, err := rc.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download skill bundle: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download skill bundle: HTTP %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func (rc *RegistryClient) verifyBundleCosign(raw []byte, sigstoreURL string) (bool, error) {
	requireCosign := os.Getenv("REFLECT_REQUIRE_SKILL_COSIGN") == "1"
	if !requireCosign && os.Getenv("REFLECT_SKIP_SKILL_COSIGN") == "1" {
		return false, nil
	}
	if strings.TrimSpace(sigstoreURL) == "" {
		if requireCosign {
			return false, errors.New("REFLECT_REQUIRE_SKILL_COSIGN=1 requires a sigstore_bundle_url")
		}
		return false, nil
	}
	cosignBin, lookErr := lookPathCosign()
	if lookErr != nil {
		if requireCosign {
			return false, errors.New("REFLECT_REQUIRE_SKILL_COSIGN=1 requires cosign on PATH")
		}
		return false, nil
	}
	sigstoreRaw, err := rc.fetchBoundedBytes(sigstoreURL, maxSigstoreBundleBytes)
	if err != nil {
		return false, fmt.Errorf("fetch sigstore bundle: %w", err)
	}
	tmpDir, err := os.MkdirTemp("", "reflect-skill-cosign-*")
	if err != nil {
		return false, fmt.Errorf("create cosign temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	artifactPath := filepath.Join(tmpDir, "bundle.tar.gz")
	sigstorePath := filepath.Join(tmpDir, "bundle.sigstore.json")
	if err := os.WriteFile(artifactPath, raw, 0o600); err != nil {
		return false, fmt.Errorf("write cosign artifact: %w", err)
	}
	if err := os.WriteFile(sigstorePath, sigstoreRaw, 0o600); err != nil {
		return false, fmt.Errorf("write sigstore bundle: %w", err)
	}

	identityRegexp := strings.TrimSpace(os.Getenv("REFLECT_SKILL_COSIGN_IDENTITY_REGEXP"))
	if identityRegexp == "" {
		identityRegexp = defaultSkillCosignIdentityRegexp
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := runCosignVerify(ctx, cosignBin, artifactPath, sigstorePath, identityRegexp, defaultSkillCosignOIDCIssuer); err != nil {
		return false, err
	}
	return true, nil
}

func defaultRunCosignVerify(ctx context.Context, cosignBin, artifactPath, sigstorePath, identityRegexp, oidcIssuer string) error {
	cmd := exec.CommandContext(
		ctx, cosignBin, "verify-blob", // #nosec G204 -- cosignBin comes from exec.LookPath("cosign") with fixed flags
		"--bundle", sigstorePath,
		"--certificate-identity-regexp", identityRegexp,
		"--certificate-oidc-issuer", oidcIssuer,
		artifactPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("cosign verify-blob failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func unpackAndVerifyBundle(raw []byte) (files map[string][]byte, treeSHA, skillMDSHA string, err error) {
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, "", "", fmt.Errorf("open gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	files = make(map[string][]byte)
	var totalBytes int64
	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return nil, "", "", fmt.Errorf("read tar entry: %w", nextErr)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, "", "", fmt.Errorf("unsupported non-regular tar entry %q", hdr.Name)
		}
		if strings.Contains(hdr.Name, "..") || strings.HasPrefix(hdr.Name, "/") || strings.HasPrefix(hdr.Name, "\\") {
			return nil, "", "", fmt.Errorf("unsafe tar entry path %q", hdr.Name)
		}
		rel := path.Clean(strings.ReplaceAll(hdr.Name, "\\", "/"))
		if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") || !filepath.IsLocal(filepath.FromSlash(rel)) {
			return nil, "", "", fmt.Errorf("unsafe tar entry path %q", hdr.Name)
		}
		data, readErr := io.ReadAll(io.LimitReader(tr, maxSkillBundleBytes-totalBytes+1))
		if readErr != nil {
			return nil, "", "", fmt.Errorf("read tar file %q: %w", rel, readErr)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxSkillBundleBytes {
			return nil, "", "", fmt.Errorf("bundle exceeds %d byte extraction cap", maxSkillBundleBytes)
		}
		files[rel] = data
	}

	if _, hasSkillMD := files["SKILL.md"]; !hasSkillMD {
		return nil, "", "", errors.New("bundle missing SKILL.md")
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	h := sha256.New()
	for _, rel := range names {
		digest := sha256HexBytes(files[rel])
		_, _ = fmt.Fprintf(h, "%s\x00%s\n", rel, digest)
		if rel == "SKILL.md" {
			skillMDSHA = digest
		}
	}
	return files, hex.EncodeToString(h.Sum(nil)), skillMDSHA, nil
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
