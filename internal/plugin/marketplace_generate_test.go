package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateMarketplaceRejectsInvalidMetadata(t *testing.T) {
	for _, tc := range []struct{ name, manifest, expect string }{
		{"missing repo", `{"name":"decent","version":"1.2.0"}`, "Git origin"},
		{"bad version", `{"name":"decent","version":"v1","repository":"org/decent"}`, "semver"},
		{"bad name", `{"name":"../decent","version":"1.2.0","repository":"org/decent"}`, "name"},
		{"duplicate key", `{"name":"decent","name":"other","version":"1.2.0"}`, "duplicate"},
		{"credential", `{"name":"decent","version":"1.2.0","repository":"https://supersecret@host.test/test.git"}`, "credential-free"},
		{"local origin", `{"name":"decent","version":"1.2.0","repository":"file:///tmp/team"}`, "HTTPS"},
		{"git client command", `{"name":"decent","version":"1.2.0","repository":"ext::sh x"}`, "HTTPS"},
		{"malformed URL", `{"name":"decent","version":"1.2.0","repository":"https://host.test/team/.."}`, "HTTPS"},
		{"url query", `{"name":"decent","version":"1.2.0","repository":"https://host.test/team.git?supersecret"}`, "HTTPS"},
		{"invalid legacy command", `{"name":"decent","version":"1.2.0","commands":[{}]}`, "command name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "plugin.json")
			if err := os.WriteFile(path, []byte(tc.manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := GenerateMarketplaceIndex(t.Context(), []string{path}); err == nil || !strings.Contains(err.Error(), tc.expect) || strings.Contains(err.Error(), "supersecret") {
				t.Fatalf("expected %q with no credential, got %v", tc.expect, err)
			}
		})
	}
}

func TestGenerateMarketplaceRejectsCaseCollisionsAndInvalidLocalSources(t *testing.T) {
	var dirs []string
	for _, name := range []string{"Alpha", "alpha"} {
		dir := t.TempDir()
		if err := WriteManifestV2(dir, &ManifestV2{Name: name, Version: "1.2.0", Repository: "org/alpha"}); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	if _, err := GenerateMarketplaceIndex(t.Context(), dirs); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("case collision: %v", err)
	}
	if _, err := GenerateMarketplaceIndex(t.Context(), nil); err == nil {
		t.Fatal("empty input accepted")
	}
	path := filepath.Join(t.TempDir(), "anything.json")
	if err := os.WriteFile(path, []byte(`{"version":42}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateMarketplaceIndex(t.Context(), []string{path}); err == nil {
		t.Fatal("unrelated input accepted")
	}
	if err := AddSource("wrong", path); err == nil {
		t.Fatal("invalid local index accepted")
	}
	if _, err := readLocalMarketplace(t.TempDir()); err == nil {
		t.Fatal("directory accepted as index")
	}
}
