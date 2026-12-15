package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
