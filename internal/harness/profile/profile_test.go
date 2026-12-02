package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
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
