package theme

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Custom themes are user-supplied palettes defined as JSON files in
// ~/.reflect/themes/<name>.json or ./.reflect/themes/<name>.json. They
// complement the built-in registry: a custom theme is loaded on demand
// and applied exactly like a built-in one.
//
// Example ~/.reflect/themes/my-theme.json:
//
//	{
//	  "name": "my-theme",
//	  "label": "My Theme",
//	  "isDark": true,
//	  "palette": {"accent": "#ff8800", "green": "#00ff88", "red": "#ff5555", ...}
//	}
//
// Only fields present in the file are set; missing palette fields fall
// back to the built-in "dark" palette so a partial theme is still usable.

var (
	customMu     sync.RWMutex
	customThemes = map[string]CustomTheme{}
)

// CustomTheme is a user-supplied theme.
type CustomTheme struct {
	Name    string  `json:"name"`
	Label   string  `json:"label,omitempty"`
	IsDark  bool    `json:"is_dark"`
	Palette Palette `json:"palette"`
}

// LoadCustomThemes scans the user and project theme directories and
// registers every valid theme. Later (project) themes shadow earlier
// (user) ones on name collision. Returns the number of themes loaded.
func LoadCustomThemes(cwd string) (int, error) {
	customMu.Lock()
	defer customMu.Unlock()
	customThemes = map[string]CustomTheme{}
	roots := []string{filepath.Join(storage.ConfigDir(), "themes")}
	if cwd != "" {
		roots = append(roots, filepath.Join(cwd, ".reflect", "themes"))
	}
	count := 0
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return count, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(root, e.Name()))
			if err != nil {
				continue
			}
			var ct CustomTheme
			if err := json.Unmarshal(data, &ct); err != nil || ct.Name == "" {
				continue
			}
			ct.Palette = mergePalette(ct.Palette)
			customThemes[strings.ToLower(ct.Name)] = ct
			count++
		}
	}
	return count, nil
}

// mergePalette fills unset fields from the built-in dark palette.
func mergePalette(p Palette) Palette {
	base := darkPalette
	if p.Panel == "" {
		p.Panel = base.Panel
	}
	if p.PromptBg == "" {
		p.PromptBg = base.PromptBg
	}
	if p.Line == "" {
		p.Line = base.Line
	}
	if p.Line2 == "" {
		p.Line2 = base.Line2
	}
	if p.Ink == "" {
		p.Ink = base.Ink
	}
	if p.Muted == "" {
		p.Muted = base.Muted
	}
	if p.Faint == "" {
		p.Faint = base.Faint
	}
	if p.Faintest == "" {
		p.Faintest = base.Faintest
	}
	if p.Accent == "" {
		p.Accent = base.Accent
	}
	if p.Green == "" {
		p.Green = base.Green
	}
	if p.Red == "" {
		p.Red = base.Red
	}
	if p.Amber == "" {
		p.Amber = base.Amber
	}
	if p.Blue == "" {
		p.Blue = base.Blue
	}
	if p.GitAdd == "" {
		p.GitAdd = base.GitAdd
	}
	if p.GitDel == "" {
		p.GitDel = base.GitDel
	}
	if p.AddBg == "" {
		p.AddBg = base.AddBg
	}
	if p.DelBg == "" {
		p.DelBg = base.DelBg
	}
	if p.AddBgWord == "" {
		p.AddBgWord = base.AddBgWord
	}
	if p.DelBgWord == "" {
		p.DelBgWord = base.DelBgWord
	}
	if p.PermBg == "" {
		p.PermBg = base.PermBg
	}
	if p.SelBg == "" {
		p.SelBg = base.SelBg
	}
	if p.AddInk == "" {
		p.AddInk = base.AddInk
	}
	if p.DelInk == "" {
		p.DelInk = base.DelInk
	}
	if p.OnAccent == "" {
		p.OnAccent = base.OnAccent
	}
	if p.CardRun == "" {
		p.CardRun = base.CardRun
	}
	if p.CardErr == "" {
		p.CardErr = base.CardErr
	}
	if p.CardPerm == "" {
		p.CardPerm = base.CardPerm
	}
	return p
}

// LookupCustomTheme returns a custom theme by name (case-insensitive).
func LookupCustomTheme(name string) (CustomTheme, bool) {
	customMu.RLock()
	defer customMu.RUnlock()
	ct, ok := customThemes[strings.ToLower(strings.TrimSpace(name))]
	return ct, ok
}

// CustomThemes returns all registered custom themes in name order.
func CustomThemes() []CustomTheme {
	customMu.RLock()
	defer customMu.RUnlock()
	out := make([]CustomTheme, 0, len(customThemes))
	for _, ct := range customThemes {
		out = append(out, ct)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// CustomThemeNames returns custom theme names in sorted order.
func CustomThemeNames() []string {
	customMu.RLock()
	defer customMu.RUnlock()
	names := make([]string, 0, len(customThemes))
	for _, ct := range customThemes {
		names = append(names, ct.Name)
	}
	sort.Strings(names)
	return names
}

// AllThemeNames returns built-in and custom theme names.
func AllThemeNames() []string {
	names := ThemeNames()
	for _, n := range CustomThemeNames() {
		if !contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// ResetCustomThemes clears all registered custom themes. Used by tests to
// restore the registry after registering fixtures; production code should
// prefer LoadCustomThemes, which rebuilds from disk.
func ResetCustomThemes() {
	customMu.Lock()
	defer customMu.Unlock()
	customThemes = map[string]CustomTheme{}
}

// RegisterCustomTheme registers a theme programmatically (tests, packages).
func RegisterCustomTheme(ct CustomTheme) error {
	if ct.Name == "" {
		return fmt.Errorf("custom theme requires a name")
	}
	ct.Palette = mergePalette(ct.Palette)
	customMu.Lock()
	customThemes[strings.ToLower(ct.Name)] = ct
	customMu.Unlock()
	return nil
}
