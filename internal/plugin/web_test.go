package plugin

import (
	"path/filepath"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/trust"
)

func TestBrowserPackagesRequireActivationAndProjectTrust(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", t.TempDir())
	t.Setenv("REFLECT_Y0_FOLDER_TRUST", "1")
	project := t.TempDir()
	m := ManifestV2{Name: "review-card", Version: "1.0.0", WebCards: []WebCard{{Title: "<script>alert(1)</script>", Draft: "Review the pending change."}}}
	dir := filepath.Join(project, ".reflect", "plugins", m.Name)
	if err := WriteManifestV2(dir, &m); err != nil {
		t.Fatal(err)
	}
	if !m.IsV2() || len(m.ValidateV2()) != 0 {
		t.Fatalf("web-only manifest: %v", m.ValidateV2())
	}
	list := func(enabled bool, count, cards int) {
		t.Helper()
		got, err := ActiveWebPackages(project, enabled)
		if err != nil || len(got) != count {
			t.Fatalf("active packages: %+v, err=%v", got, err)
		}
		if count > 0 && (got[0].Name != m.Name || got[0].Scope != ScopeProject || len(got[0].Cards) != cards) {
			t.Fatalf("unexpected contributions: %+v", got)
		}
	}
	list(true, 0, 0)
	store, err := trust.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(project, "test"); err != nil {
		t.Fatal(err)
	}
	list(true, 0, 0)
	if err := SetInstalledEnabled(project, m.Name, true); err != nil {
		t.Fatal(err)
	}
	list(true, 1, 1)
	list(false, 1, 0)
	if err := store.Untrust(project); err != nil {
		t.Fatal(err)
	}
	list(true, 0, 0)
	if err := store.Trust(project, "test"); err != nil {
		t.Fatal(err)
	}
	if err := SetInstalledEnabled(project, m.Name, false); err != nil {
		t.Fatal(err)
	}
	list(true, 0, 0)
	m.WebCards = []WebCard{{Body: "Needs a title"}}
	if err := WriteManifestV2(dir, &m); err != nil {
		t.Fatal(err)
	}
	if err := SetInstalledEnabled(project, m.Name, true); err == nil {
		t.Fatal("incomplete card activated")
	}
	if err := Install(dir); err == nil {
		t.Fatal("incomplete card installed")
	}
	m.WebCards[0].Title = "Instructions"
	if err := WriteManifestV2(dir, &m); err != nil {
		t.Fatal(err)
	}
	if err := Install(dir); err != nil {
		t.Fatalf("install web-only package: %v", err)
	}
	if err := SetInstalledEnabled("", m.Name, true); err != nil {
		t.Fatal(err)
	}
	packages, err := ActiveWebPackages("", true)
	if err != nil || len(packages) != 1 || packages[0].Scope != ScopeUser || len(packages[0].Cards) != 1 {
		t.Fatalf("installed browser package: %+v, %v", packages, err)
	}
}
