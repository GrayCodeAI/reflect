package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOrderedLayersAndProviderReplacement(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("bundles/local.json", `{"bundles":["plugin:demo"],"plugins":[{"id":"model","config":{"name":"local"}}]}`)
	write("profiles/test.json", `{"bundles":["local"],"plugins":[{"id":"model","config":{"name":"profile"}}]}`)
	write("patch.json", `{"plugins":[{"id":"model","config":{"name":"home"}}]}`)
	overlay := write("cli.json", `{"plugins":[{"id":"model","config":{"name":"cli"}}]}`)
	fromPackage := func(name string) (Layer, error) {
		if name != "demo" {
			t.Fatalf("unexpected package %s", name)
		}
		return Layer{Plugins: []Binding{{ID: "model", Plugin: "model.demo", Config: json.RawMessage(`{"name":"package"}`)}}}, nil
	}
	layers, err := LoadLayers(dir, "test", nil, []string{overlay}, fromPackage)
	if err != nil {
		t.Fatal(err)
	}
	slots := []Slot{{ID: "model", Kind: "model", Plugin: "model.default"}}
	alternatives := []Provider{{Name: "model.demo", Kind: "model", Validate: func(raw json.RawMessage) error {
		var config struct {
			Name string `json:"name"`
		}
		return Decode(raw, &config)
	}}}
	for i, want := range []string{"package", "local", "profile", "home", "cli"} {
		p, err := Resolve(slots, alternatives, layers[:i+2])
		if err != nil {
			t.Fatal(err)
		}
		if got := string(p.Config("model")); got != `{"name":"`+want+`"}` {
			t.Fatalf("stage %d: %s", i, got)
		}
		p.Rows()[0].Config[0] = 'x'
		p.Config("model")[0] = 'y'
		if p.Config("model")[0] != '{' {
			t.Fatal("mutable plan config")
		}
	}
	layers = append(layers, Layer{Plugins: []Binding{{ID: "model", Plugin: "model.default"}}})
	plan, err := Resolve(slots, alternatives, layers)
	if err != nil || plan.Config("model") != nil {
		t.Fatalf("provider replacement: %v, %s", err, plan.Config("model"))
	}
}

func TestDynamicServiceRowsFollowLayerOrder(t *testing.T) {
	var validated json.RawMessage
	providers := []Provider{
		{Name: "timer", Kind: "service", Dynamic: true, Requires: []string{"model"}, Validate: func(raw json.RawMessage) error {
			validated = raw
			var cfg struct {
				Delay int `json:"delay"`
			}
			return Decode(raw, &cfg)
		}},
		{Name: "clock", Kind: "service", Dynamic: true},
	}
	slots := []Slot{{ID: "model", Kind: "model", Plugin: "model.default"}}
	disabled, enabled := false, true
	layers := []Layer{
		{Plugins: []Binding{
			{ID: "team.first", Plugin: "timer", Config: json.RawMessage(`{"delay":1}`)},
			{ID: "team.second", Plugin: "clock", Enabled: &disabled},
		}},
		{Plugins: []Binding{
			{ID: "team.first", Config: json.RawMessage(`{"delay":2}`)},
			{ID: "team.second", Enabled: &enabled},
		}},
		{Plugins: []Binding{{ID: "team.first", Plugin: "clock"}}},
	}
	resolve := func(layers []Layer) Plan {
		t.Helper()
		p, err := Resolve(slots, providers, layers)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if rows := resolve(nil).Rows(); len(rows) != 1 {
		t.Fatalf("catalog registration added services: %+v", rows)
	}
	p := resolve(layers[:1])
	if p.Choice("team.first") != "timer" || p.Enabled("team.second") {
		t.Fatalf("unexpected initial bindings: %+v", p.Rows())
	}
	p = resolve(layers[:2])
	if !p.Enabled("team.second") || string(p.Config("team.first")) != `{"delay":2}` {
		t.Fatalf("overlays did not take effect: %+v", p.Rows())
	}
	// Neither the validator nor the caller owns the resolved configuration.
	validated[0] = 'x'
	layers[1].Plugins[0].Config[0] = 'x'
	p.Rows()[1].Config[0] = 'x'
	if got := string(p.Config("team.first")); got != `{"delay":2}` {
		t.Fatalf("mutable plan: %s", got)
	}
	providers[0].Requires[0] = "other"
	p.Rows()[1].Requires[0] = "changed"
	if got := p.Rows()[1].Requires; !slices.Equal(got, []string{"model"}) {
		t.Fatalf("mutable dependencies: %v", got)
	}
	p = resolve(layers)
	var ids []string
	for _, r := range p.Rows() {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"model", "team.first", "team.second"}) ||
		p.Choice("team.first") != "clock" || p.Config("team.first") != nil || len(p.Rows()[1].Requires) != 0 {
		t.Fatalf("provider replacement reordered or retained old config: %+v", p.Rows())
	}
}

func TestDynamicServiceRejectsInvalidDeclarations(t *testing.T) {
	providers := []Provider{
		{Name: "clock", Kind: "service", Dynamic: true},
		{Name: "private", Kind: "service"},
	}
	slots := []Slot{
		{ID: "model", Kind: "model", Plugin: "model.default"},
		{ID: "tool.Read", Kind: "read", Plugin: "builtin.read"},
		{ID: "tools", Kind: "tools", Plugin: "tools.standard"},
		{ID: "command.exec", Kind: "cli", Plugin: "builtin.exec"},
		{ID: "slash.help", Kind: "slash", Plugin: "builtin.help"},
	}
	for _, id := range []string{"", "foo", ".foo", "foo.", "foo..clock", "foo/clock", "../foo", "Foo.clock", "foo.Λ", "foo.2nd", "model", "model.unknown", "tool.Reed", "tools.plus", "command.exce", "slash.unknown"} {
		_, err := Resolve(slots, providers, []Layer{{Plugins: []Binding{{ID: id, Plugin: "clock"}}}})
		if err == nil {
			t.Errorf("accepted invalid service ID %q", id)
		}
	}
	for _, b := range []Binding{{ID: "acme.clock"}, {ID: "acme.clock", Plugin: "typo"}, {ID: "acme.clock", Plugin: "private"}, {ID: "acme.clock", Plugin: "model.default"}, {ID: "command.exec", Plugin: "clock"}, {ID: "acme.clock", Plugin: "clock", Config: json.RawMessage(`{"unexpected":true}`)}} {
		if _, err := Resolve(slots, providers, []Layer{{Plugins: []Binding{b}}}); err == nil {
			t.Errorf("accepted invalid binding: %+v", b)
		}
	}
	for _, replacement := range []string{"private", "model.default", "typo"} {
		layers := []Layer{{Plugins: []Binding{{ID: "acme.clock", Plugin: "clock"}}}, {Plugins: []Binding{{ID: "acme.clock", Plugin: replacement}}}}
		if _, err := Resolve(slots, providers, layers); err == nil {
			t.Errorf("accepted incompatible replacement %q", replacement)
		}
	}
	if _, err := Resolve(slots, []Provider{{Name: "oops", Kind: "model", Dynamic: true}}, nil); err == nil {
		t.Fatal("accepted a dynamic model provider")
	}
}

func TestConfiguredServiceDependenciesResolveAfterOverlays(t *testing.T) {
	var selected []string
	var received json.RawMessage
	calls := 0
	prompt := Provider{
		Name: "prompt.service", Kind: "prompt", Requires: []string{"team.base"},
		ConfigRequires: func(raw json.RawMessage) ([]string, error) {
			calls++
			received = raw
			err := Decode(raw, &selected)
			return selected, err
		},
	}
	slots := []Slot{{ID: "prompt", Kind: "prompt", Plugin: "prompt.default"}}
	layers := []Layer{
		{Plugins: []Binding{{ID: "prompt", Plugin: prompt.Name, Config: json.RawMessage(`["team.old"]`)}}},
		{Plugins: []Binding{{ID: "prompt", Config: json.RawMessage(`["team.new"]`)}}},
	}
	plan, err := Resolve(slots, []Provider{prompt}, layers)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !slices.Equal(selected, []string{"team.new"}) {
		t.Fatalf("dependency calls=%d selected=%v", calls, selected)
	}
	selected[0] = "other"
	prompt.Requires[0] = "other"
	received[0] = 'x'
	row := plan.Rows()[0]
	if !slices.Equal(row.Requires, []string{"team.base", "team.new"}) || string(row.Config) != `["team.new"]` {
		t.Fatalf("mutable result: %+v", row)
	}
	layers[1].Plugins[0].Config = json.RawMessage(`"invalid"`)
	if _, err := Resolve(slots, []Provider{prompt}, layers); err == nil || !strings.Contains(err.Error(), "dependencies for prompt (prompt.service)") {
		t.Fatalf("invalid dependencies: %v", err)
	}
}

func TestRejectInvalidBindingsAndBundles(t *testing.T) {
	off := false
	slots := []Slot{{ID: "model", Kind: "model", Plugin: "base"}, {ID: "cmd", Kind: "cmd", Plugin: "builtin", Optional: true}}
	for _, binding := range []Binding{{ID: "model", Enabled: &off}, {ID: "unknown"}, {ID: "model", Plugin: "builtin"}, {ID: "model", Config: json.RawMessage(`{"unused":true}`)}} {
		if _, err := Resolve(slots, nil, []Layer{{Plugins: []Binding{binding}}}); err == nil {
			t.Fatalf("accepted %+v", binding)
		}
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bundles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bundles", "cycle.json"), []byte(`{"bundles":["cycle"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cycle", "../escape", "plugin:../escape", "plugin:absent"} {
		if _, err := LoadLayers(dir, "test", map[string]Layer{"test": {Bundles: []string{name}}}, nil, nil); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	chain := func(name string) (Layer, error) { return Layer{Bundles: []string{"plugin:" + name + "x"}}, nil }
	_, err := LoadLayers(dir, "test", map[string]Layer{"test": {Bundles: []string{"plugin:x"}}}, nil, chain)
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("unbounded expansion: %v", err)
	}
	for _, data := range []string{`{"unknown":1}`, `{} {}`} {
		if Decode([]byte(data), &Layer{}) == nil {
			t.Errorf("accepted %s", data)
		}
	}
}
