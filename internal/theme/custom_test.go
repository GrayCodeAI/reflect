package theme

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCustomThemeLoadAndLookup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REFLECT_CONFIG_DIR", dir)
	themesDir := filepath.Join(dir, "themes")
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themesDir, "ocean.json"), []byte(`{
		"name": "ocean",
		"label": "Ocean",
		"isDark": true,
		"palette": {"accent": "#ff8800", "green": "#00ff88"}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themesDir, "broken.json"), []byte(`not json`), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := LoadCustomThemes("")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("loaded %d themes, want 1", n)
	}
	ct, ok := LookupCustomTheme("ocean")
	if !ok {
		t.Fatal("ocean theme not found")
	}
	if ct.Palette.Accent != "#ff8800" || ct.Palette.Green != "#00ff88" {
		t.Fatalf("palette = %+v", ct.Palette)
	}
	// Missing fields fall back to the built-in dark palette.
	if ct.Palette.Red != darkPalette.Red {
		t.Fatalf("Red fallback = %q, want %q", ct.Palette.Red, darkPalette.Red)
	}
	if _, ok := LookupCustomTheme("missing"); ok {
		t.Fatal("missing theme should not resolve")
	}
}

func TestRegisterCustomThemeRequiresName(t *testing.T) {
	if err := RegisterCustomTheme(CustomTheme{}); err == nil {
		t.Fatal("expected error for nameless theme")
	}
	if err := RegisterCustomTheme(CustomTheme{Name: "x", Palette: Palette{Accent: "#111111"}}); err != nil {
		t.Fatal(err)
	}
	if ct, ok := LookupCustomTheme("x"); !ok || ct.Palette.Accent != "#111111" {
		t.Fatalf("registered theme = %+v ok=%v", ct, ok)
	}
}

func TestAllThemeNamesIncludesCustom(t *testing.T) {
	if err := RegisterCustomTheme(CustomTheme{Name: "unique-test-theme"}); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range AllThemeNames() {
		if n == "unique-test-theme" {
			found = true
		}
	}
	if !found {
		t.Fatal("custom theme missing from AllThemeNames")
	}
}
