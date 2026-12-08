package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func decodedLayer(t *testing.T, data string) Layer {
	t.Helper()
	l, err := DecodeLayer([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestPresetOverlayAtSelectionPoint(t *testing.T) {
	layers := []Layer{
		decodedLayer(t, `{"presets":{
		  "base":{"plugins":[{"id":"team.first","plugin":"clock","config":{"old":1}},{"id":"team.second","plugin":"clock","enabled":false}]},
		  "review":{"use":["base"],"plugins":[{"id":"team.second","enabled":true},{"id":"team.third","plugin":"clock"}]},
		  "unused":{"plugins":[{"id":"team.dormant","plugin":"package.absent.service"}]}
		},"use":["review"],"plugins":[{"id":"team.second","enabled":false}]}`),
		decodedLayer(t, `{"presets":{"base":{"plugins":[{"id":"team.first","config":{"new":2}}]},"review":{"plugins":[{"id":"team.third","plugin":"other"},{"id":"team.fourth","plugin":"clock"}]}}}`),
		decodedLayer(t, `{"plugins":[{"id":"team.third","enabled":false}]}`),
	}
	clock := Provider{Name: "clock", Kind: "service", Dynamic: true, Validate: func(raw json.RawMessage) error { return nil }}
	other := Provider{Name: "other", Kind: "service", Dynamic: true}
	p, err := Resolve(nil, []Provider{clock, other}, layers)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range p.Rows() {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"team.first", "team.second", "team.third", "team.fourth"}) ||
		string(p.Config("team.first")) != `{"new":2}` || p.Enabled("team.second") || p.Enabled("team.third") ||
		p.Rows()[2].Plugin != "other" {
		t.Fatalf("unexpected mounted rows: %+v", p.Rows())
	}
	// Multiple callers can resolve the same declarations independently.
	if layers[0].Use[0] != "review" || string(layers[0].Presets["base"].Plugins[0].Config) != `{"old":1}` {
		t.Fatal("expansion mutated input")
	}
}

func TestPresetUseReplacementAndProviderDiscovery(t *testing.T) {
	catalog := decodedLayer(t, `{"presets":{
		"retired":{"plugins":[{"id":"team.retired","plugin":"package.retired.one"}]},
		"current":{"plugins":[{"id":"team.selected","plugin":"package.old.two","config":{"from":"old"}}]},
		"review":{"use":["retired"]},
		"standalone":{"use":["retired"],"plugins":[{"id":"team.standalone","plugin":"standalone"}]}}}`)
	patch := decodedLayer(t, `{"presets":{
		"review":{"use":["current"],"plugins":[{"id":"team.selected","plugin":"package.new.two"}]},
		"standalone":{"use":[]}},"use":["standalone","review"]}`)
	c, err := compose([]Layer{catalog, patch})
	layers := c.Layers
	if err != nil {
		t.Fatal(err)
	}
	if len(layers[0].Plugins) != 0 || layers[0].Presets != nil || len(layers[1].Plugins) != 2 ||
		layers[1].Plugins[0].ID != "team.standalone" || layers[1].Plugins[1].Plugin != "package.new.two" ||
		layers[1].Plugins[1].Config != nil || layers[1].Use != nil {
		t.Fatalf("unexpected package discovery input: %+v", layers)
	}
}

func TestLoadPresetsFromInstalledBundle(t *testing.T) {
	home := t.TempDir()
	template := decodedLayer(t, `{"bundles":["plugin:tools"],"plugins":[{"id":"model","plugin":"profile"}]}`)
	loaded := 0
	installed := func(name string) (Layer, error) {
		loaded++
		if name != "tools" {
			t.Fatalf("unexpected package load: %s", name)
		}
		return decodedLayer(t, `{"presets":{"base":{"plugins":[{"id":"model","plugin":"package"}]},"review":{"use":["base"]}}}`), nil
	}
	if err := os.WriteFile(filepath.Join(home, "patch.json"), []byte(`{"presets":{"review":{"plugins":[{"id":"model","plugin":"home-preset"}]}},"plugins":[{"id":"model","plugin":"home-root"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(home, "explicit.json")
	if err := os.WriteFile(overlay, []byte(`{"plugins":[{"id":"model","plugin":"cli-root"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	layers, err := LoadLayers(home, "test", map[string]Layer{"test": template}, []string{overlay}, installed, "review")
	if err != nil {
		t.Fatal(err)
	}
	var plugins []string
	for _, l := range layers {
		for _, b := range l.Plugins {
			plugins = append(plugins, b.Plugin)
		}
	}
	if loaded != 1 || !slices.Equal(plugins, []string{"profile", "home-preset", "home-root", "cli-root"}) {
		t.Fatalf("package loads=%d, plugins=%v", loaded, plugins)
	}
}

func TestPresetValidation(t *testing.T) {
	for _, tc := range []struct{ data, want string }{
		{`{"presets":{"../p":{}}}`, "invalid preset name"},
		{`{"use":["plugin:tools"]}`, "invalid preset name"},
		{`{"use":["./project"]}`, "invalid preset name"},
		{`{"use":["absent"]}`, "unknown preset"},
		{`{"presets":{"unused":{"use":["absent"]}}}`, "unknown preset"},
		{`{"presets":{"a":{"use":["b"]},"b":{"use":["a"]}}}`, "a -> b -> a"},
		{`{"presets":{"a":{"plugins":[{}]}}}`, "without an id"},
	} {
		t.Run(tc.data, func(t *testing.T) {
			if _, err := Resolve(nil, nil, []Layer{decodedLayer(t, tc.data)}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
	for _, data := range []string{`{"presets":{"bad":{"bundles":["plugin:foo"]}}}`, `{"presets":{"bad":{"plugins":[{"id":"row","command":"run"}]}}}`} {
		if _, err := DecodeLayer([]byte(data)); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
}

func TestPresetExpansionLimits(t *testing.T) {
	check := func(l Layer, want string) {
		t.Helper()
		_, err := compose([]Layer{l})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q, got %v", want, err)
		}
	}
	// Sort the leaves first to exercise depth checking on cached subtrees.
	catalog := map[string]Preset{"p00": {}}
	for i := 1; i <= maxPresetDepth; i++ {
		catalog[fmt.Sprintf("p%02d", i)] = Preset{Use: []string{fmt.Sprintf("p%02d", i-1)}}
	}
	check(Layer{Presets: catalog}, "nesting limit")
	catalog = map[string]Preset{"p00": {}}
	for i := 1; i < 9; i++ {
		last := fmt.Sprintf("p%02d", i-1)
		catalog[fmt.Sprintf("p%02d", i)] = Preset{Use: []string{last, last}}
	}
	check(Layer{Presets: catalog, Use: []string{"p08"}}, "expansion limit")
	plugins := make([]Binding, 257)
	for i := range plugins {
		plugins[i] = Binding{ID: "shared.id"}
	}
	use := make([]string, 256)
	for i := range use {
		use[i] = "many"
	}
	check(Layer{Presets: map[string]Preset{"many": {Plugins: plugins}}, Use: use}, "binding limit")
}

func TestChildSelectionReadsPrivatePresetSnapshot(t *testing.T) {
	layer := decodedLayer(t, `{"presets":{"parent":{"plugins":[{"id":"tool.Read","enabled":false}]},"child":{"use":["parent"],"plugins":[{"id":"prompt","config":{"text":"original"}}]}}}`)
	plan, err := Resolve(nil, nil, []Layer{layer})
	if err != nil {
		t.Fatal(err)
	}
	*layer.Presets["parent"].Plugins[0].Enabled = true
	layer.Presets["child"].Use[0] = "absent"
	layer.Presets["child"].Plugins[0].Config[0] = 'x'
	bindings, err := plan.PresetBindings("child")
	if err != nil {
		t.Fatal(err)
	}
	*bindings[0].Enabled = true
	bindings[1].Config[0] = 'x'
	again, err := plan.PresetBindings("child")
	if err != nil || *again[0].Enabled || string(again[1].Config) != `{"text":"original"}` {
		t.Fatalf("mutable child preset: %+v %v", again, err)
	}
}
