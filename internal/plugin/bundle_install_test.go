package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestSkillBundle(t *testing.T, files map[string]string) (raw []byte, bundleSHA, treeSHA, skillMDSHA string) {
	t.Helper()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	for rel, content := range files {
		b := []byte(content)
		if err := tw.WriteHeader(&tar.Header{
			Name: rel,
			Mode: 0o644,
			Size: int64(len(b)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(tarBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	raw = gzBuf.Bytes()
	bundleSHA = sha256HexBytes(raw)
	_, treeSHA, skillMDSHA, err := unpackAndVerifyBundle(raw)
	if err != nil {
		t.Fatalf("unpackAndVerifyBundle: %v", err)
	}
	sum := sha256.Sum256([]byte(files["SKILL.md"]))
	if skillMDSHA != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected SKILL.md hash")
	}
	return raw, bundleSHA, treeSHA, skillMDSHA
}

func TestInstallPinnedVerifiesDigestsAndWritesLockfile(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("REFLECT_STATE_DIR", filepath.Join(tmpHome, "state"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmpHome, "state"))

	skillMD := "---\nname: code-review\ndescription: Reviews code diffs.\nversion: 1.0.0\nauthor: GrayCodeAI\nlicense: MIT\ncategory: engineering\ntags: [review]\n---\n\n# Code review\n\nCheck git diff HEAD.\n"
	raw, bundleSHA, treeSHA, skillMDSHA := buildTestSkillBundle(t, map[string]string{
		"SKILL.md": skillMD,
	})
	bundleFile := filepath.Join(tmpHome, "code-review-1.0.0.tar.gz")
	if err := os.WriteFile(bundleFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	idx := SkillIndex{
		Version: 1,
		Skills: []SkillEntry{
			{
				Name:          "code-review",
				Description:   "Reviews code diffs.",
				Repo:          "GrayCodeAI/graycode-skills",
				Path:          "categories/engineering/code-review",
				Version:       "1.0.0",
				SHA256:        skillMDSHA,
				SkillMDSHA256: skillMDSHA,
				TreeSHA256:    treeSHA,
				Ref:           "skill/code-review/v1.0.0",
				Versions: map[string]SkillVersionPin{
					"1.0.0": {
						Ref:           "skill/code-review/v1.0.0",
						TreeSHA256:    treeSHA,
						SkillMDSHA256: skillMDSHA,
						Bundle: &SkillBundleRef{
							Filename: "code-review-1.0.0.tar.gz",
							URL:      "file://" + bundleFile,
							SHA256:   bundleSHA,
						},
					},
				},
			},
		},
	}
	idxPath := filepath.Join(tmpHome, "registry.json")
	idxBytes, _ := json.Marshal(idx)
	if err := os.WriteFile(idxPath, idxBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	rc := &RegistryClient{IndexURL: idxPath, CacheDir: tmpHome}
	msg, err := rc.InstallPinned("code-review@1.0.0", "user")
	if err != nil {
		t.Fatalf("InstallPinned: %v", err)
	}
	if !strings.Contains(msg, "code-review@1.0.0") {
		t.Fatalf("unexpected install message: %s", msg)
	}

	if drift := VerifyInstalledSkills("user"); len(drift) != 0 {
		t.Fatalf("expected zero drift right after pinned install, got %v", drift)
	}

	// Tampering the bundle must fail digest verification cleanly.
	if err := os.WriteFile(bundleFile, append(raw, 'x'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.InstallPinned("code-review@1.0.0", "user"); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("expected digest mismatch error on tampered bundle, got %v", err)
	}
}

func TestUnpackAndVerifyBundleRejectsPathTraversalAndSymlinks(t *testing.T) {
	badPaths := []string{
		"../escape.txt",
		"sub/../../escape.txt",
		"/etc/passwd",
		`\etc\passwd`,
		`a\..\b`,
	}
	for _, bad := range badPaths {
		var tarBuf bytes.Buffer
		tw := tar.NewWriter(&tarBuf)
		if err := tw.WriteHeader(&tar.Header{
			Name:     bad,
			Mode:     0o644,
			Size:     2,
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte("hi")); err != nil {
			t.Fatal(err)
		}
		_ = tw.Close()

		var gzBuf bytes.Buffer
		gw := gzip.NewWriter(&gzBuf)
		_, _ = gw.Write(tarBuf.Bytes())
		_ = gw.Close()

		if _, _, _, err := unpackAndVerifyBundle(gzBuf.Bytes()); err == nil {
			t.Fatalf("expected error for unsafe tar path %q, got nil", bad)
		}
	}

	// Symlink entries must also be rejected.
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "SKILL.md",
		Linkname: "/etc/passwd",
		Typeflag: tar.TypeSymlink,
	}); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(tarBuf.Bytes())
	_ = gw.Close()

	if _, _, _, err := unpackAndVerifyBundle(gzBuf.Bytes()); err == nil {
		t.Fatalf("expected error for symlink tar entry, got nil")
	}

	// writeStagedBundle must also reject traversal defensively.
	staged := filepath.Join(t.TempDir(), "staged")
	if err := writeStagedBundle(staged, map[string][]byte{"../evil": []byte("x")}, ""); err == nil {
		t.Fatalf("expected error for traversal in writeStagedBundle, got nil")
	}
	// Valid nested bundle writes scripts with executable mode inside root.
	if err := writeStagedBundle(staged, map[string][]byte{
		"SKILL.md":        []byte("# Skill\n"),
		"scripts/lint.sh": []byte("#!/bin/sh\necho ok\n"),
	}, "# Skill\n"); err != nil {
		t.Fatalf("writeStagedBundle nested: %v", err)
	}
	info, err := os.Stat(filepath.Join(staged, "scripts", "lint.sh"))
	if err != nil {
		t.Fatalf("stat script: %v", err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("expected script executable bit set, got %o", info.Mode().Perm())
	}
}

func TestInstallPinnedCosignVerificationAndTreeDrift(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("REFLECT_STATE_DIR", filepath.Join(tmpHome, "state"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmpHome, "state"))
	t.Setenv("REFLECT_REQUIRE_SKILL_COSIGN", "1")

	skillMD := "---\nname: sec-check\ndescription: Audits scripts.\nversion: 1.0.0\nauthor: GrayCodeAI\nlicense: MIT\ncategory: security\ntags: [security]\n---\n\n# Security check\n\nInspect staged files.\n"
	raw, bundleSHA, treeSHA, skillMDSHA := buildTestSkillBundle(t, map[string]string{
		"SKILL.md":        skillMD,
		"scripts/lint.sh": "#!/bin/sh\necho ok\n",
	})
	bundleFile := filepath.Join(tmpHome, "sec-check-1.0.0.tar.gz")
	sigFile := filepath.Join(tmpHome, "sec-check-1.0.0.tar.gz.sigstore.json")
	if err := os.WriteFile(bundleFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sigFile, []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle+json;version=0.3"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	writeIndex := func(sigURL string) string {
		idx := SkillIndex{
			Version: 1,
			Skills: []SkillEntry{{
				Name:          "sec-check",
				Description:   "Audits scripts.",
				Repo:          "GrayCodeAI/graycode-skills",
				Path:          "categories/security/sec-check",
				Version:       "1.0.0",
				SHA256:        skillMDSHA,
				SkillMDSHA256: skillMDSHA,
				TreeSHA256:    treeSHA,
				Ref:           "skill/sec-check/v1.0.0",
				Versions: map[string]SkillVersionPin{
					"1.0.0": {
						Ref:           "skill/sec-check/v1.0.0",
						TreeSHA256:    treeSHA,
						SkillMDSHA256: skillMDSHA,
						Bundle: &SkillBundleRef{
							Filename:          "sec-check-1.0.0.tar.gz",
							URL:               "file://" + bundleFile,
							SigstoreBundleURL: sigURL,
							SHA256:            bundleSHA,
						},
					},
				},
			}},
		}
		idxPath := filepath.Join(tmpHome, "registry.json")
		b, _ := json.Marshal(idx)
		if err := os.WriteFile(idxPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return idxPath
	}

	origLook := lookPathCosign
	origRun := runCosignVerify
	t.Cleanup(func() {
		lookPathCosign = origLook
		runCosignVerify = origRun
	})

	// Missing sigstore_bundle_url fails closed when REFLECT_REQUIRE_SKILL_COSIGN=1.
	rc := &RegistryClient{IndexURL: writeIndex(""), CacheDir: tmpHome}
	if _, err := rc.InstallPinned("sec-check@1.0.0", "user"); err == nil || !strings.Contains(err.Error(), "sigstore_bundle_url") {
		t.Fatalf("expected missing sigstore_bundle_url error, got %v", err)
	}

	// Failing cosign verification blocks installation.
	rc = &RegistryClient{IndexURL: writeIndex("file://" + sigFile), CacheDir: tmpHome}
	lookPathCosign = func() (string, error) { return "/usr/bin/cosign", nil }
	runCosignVerify = func(_ context.Context, _, _, _, _, _ string) error {
		return errors.New("bad signature")
	}
	if _, err := rc.InstallPinned("sec-check@1.0.0", "user"); err == nil || !strings.Contains(err.Error(), "bad signature") {
		t.Fatalf("expected cosign failure to block install, got %v", err)
	}

	// Passing cosign verification succeeds and annotates message.
	var verified bool
	runCosignVerify = func(_ context.Context, _, artifactPath, sigstorePath, identityRegexp, oidcIssuer string) error {
		if artifactPath == "" || sigstorePath == "" || identityRegexp == "" || oidcIssuer == "" {
			return errors.New("missing cosign args")
		}
		verified = true
		return nil
	}
	msg, err := rc.InstallPinned("sec-check@1.0.0", "user")
	if err != nil {
		t.Fatalf("InstallPinned with cosign: %v", err)
	}
	if !verified || !strings.Contains(msg, "cosign verified") {
		t.Fatalf("expected cosign verified message, got %q (verified=%v)", msg, verified)
	}
	if drift := VerifyInstalledSkills("user"); len(drift) != 0 {
		t.Fatalf("expected zero drift after install, got %v", drift)
	}

	// Tampering with a script file (not SKILL.md) must trigger tree drift!
	scriptPath := filepath.Join(tmpHome, "state", "skills", "sec-check", "scripts", "lint.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho tampered\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	drift := VerifyInstalledSkills("user")
	if len(drift) == 0 || !strings.Contains(drift[0], "tree drift") {
		t.Fatalf("expected tree drift after tampering script, got %v", drift)
	}
}
