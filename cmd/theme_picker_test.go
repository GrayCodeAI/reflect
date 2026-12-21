package cmd

import (
	"strings"
	"testing"

	internaltheme "github.com/GrayCodeAI/reflect/internal/theme"
)

func TestBuildThemeChoicesUsesRegistryOrderAndAutoEntry(t *testing.T) {
	choices := buildThemeChoices()
	if len(choices) != 21 {
		t.Fatalf("theme choices = %d, want 21 palettes plus auto", len(choices))
	}
	if choices[0].Name != "dark" || choices[len(choices)-1].Name != "auto" {
		t.Fatalf("theme choice bounds = %q ... %q", choices[0].Name, choices[len(choices)-1].Name)
	}
}

func TestThemePickerPaletteUsesSelectedTheme(t *testing.T) {
	dark := themePickerPalette("dark")
	tau := themePickerPalette("tau")
	if dark.Panel == tau.Panel || dark.Accent == tau.Accent {
		t.Fatal("theme picker palette did not change with selected theme")
	}
	if got := themePickerPalette("does-not-exist"); got.Panel != dark.Panel {
		t.Fatal("unknown theme should fall back to dark palette")
	}
	if preview := renderThemePreview("tau"); !strings.Contains(preview, "Panel:") {
		t.Fatalf("theme preview missing panel row: %q", preview)
	}
}

func TestThemePickerZeroValueIsUsable(t *testing.T) {
	picker := &ThemePicker{}
	picker.Open()
	if picker.Selected() == nil {
		t.Fatal("zero-value theme picker did not initialize a selection")
	}
	if view := picker.View(); view.Content == "" {
		t.Fatal("zero-value theme picker rendered empty content")
	}
}

func TestThemePickerIncludesCustomThemes(t *testing.T) {
	// Registering mutates the process-global theme registry, so snapshot
	// and restore it: a leaked custom theme changes the count asserted
	// by TestBuildThemeChoicesUsesRegistryOrderAndAutoEntry.
	before := internaltheme.CustomThemes()
	t.Cleanup(func() {
		// Re-register only the pre-existing custom themes.
		internaltheme.ResetCustomThemes()
		for _, ct := range before {
			_ = internaltheme.RegisterCustomTheme(ct)
		}
	})
	if err := internaltheme.RegisterCustomTheme(internaltheme.CustomTheme{
		Name:    "ocean-picker-test",
		Label:   "Ocean Picker Test",
		IsDark:  true,
		Palette: internaltheme.Palette{Accent: "#ff8800"},
	}); err != nil {
		t.Fatal(err)
	}
	picker := NewThemePicker()
	picker.OpenWithCurrent("ocean-picker-test")
	if picker.Selected() == nil || picker.Selected().Name != "ocean-picker-test" {
		t.Fatalf("picker did not pre-select custom theme: %+v", picker.Selected())
	}
	found := false
	for _, c := range buildThemeChoices() {
		if c.Name == "ocean-picker-test" && strings.Contains(c.Desc, "custom") {
			found = true
		}
		if c.Name == "auto" && c != buildThemeChoices()[len(buildThemeChoices())-1] {
			t.Fatal("auto must remain last")
		}
	}
	if !found {
		t.Fatal("custom theme missing from picker choices")
	}
}
