// Package profile resolves an invocation's plugin bindings before starting services.
package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Slot defines one host capability and the plugin used by default.
type Slot struct {
	ID, Kind, Plugin string
	Optional         bool
	// DefaultProvider gives a host-contributed default its validation and dependency contract.
	DefaultProvider *Provider
}

// Provider describes another implementation of a slot's contract.
// Validate checks configuration before any component is started.
type Provider struct {
	Name, Kind string
	Validate   func(json.RawMessage) error
	// Dynamic permits a service provider to supply new profile rows.
	Dynamic bool
	// Requires lists plugin row IDs used by this implementation.
	Requires []string
	// ConfigRequires derives additional dependencies from the final row config.
	ConfigRequires func(json.RawMessage) ([]string, error)
}

// Row is one resolved binding in a profile.
type Row struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"`
	Plugin   string          `json:"plugin"`
	Enabled  bool            `json:"enabled"`
	Config   json.RawMessage `json:"config,omitempty"`
	Requires []string        `json:"requires,omitempty"`
}

// Plan is immutable after resolution and can be shared by sessions.
type Plan struct {
	rows    []Row
	index   map[string]int
	presets presetCatalog
}

func (p Plan) Enabled(id string) bool { i, ok := p.index[id]; return ok && p.rows[i].Enabled }

func (p Plan) Choice(id string) string {
	if p.Enabled(id) {
		return p.rows[p.index[id]].Plugin
	}
	return ""
}

func (p Plan) Config(id string) json.RawMessage {
	if p.Enabled(id) {
		return bytes.Clone(p.rows[p.index[id]].Config)
	}
	return nil
}

func (p Plan) Rows() []Row {
	rows := slices.Clone(p.rows)
	for i := range rows {
		rows[i].Config = bytes.Clone(rows[i].Config)
		rows[i].Requires = slices.Clone(rows[i].Requires)
	}
	return rows
}

// Binding patches a slot or introduces a named instance of a dynamic service.
// Changing the implementation resets its config. An explicit config replaces it.
type Binding struct {
	ID      string          `json:"id"`
	Plugin  string          `json:"plugin,omitempty"`
	Enabled *bool           `json:"enabled,omitempty"`
	Config  json.RawMessage `json:"config,omitempty"`
}

// Layer applies bundles, then the selected presets, then its local bindings.
type Layer struct {
	Bundles []string          `json:"bundles,omitempty"`
	Presets map[string]Preset `json:"presets,omitempty"`
	Use     []string          `json:"use,omitempty"`
	Plugins []Binding         `json:"plugins,omitempty"`
}

func Decode(data []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one JSON value")
	}
	return nil
}

// Resolve checks identity, contract compatibility, required slots and all
// provider configuration before returning the effective plugin tree.
func Resolve(slots []Slot, alternatives []Provider, layers []Layer) (Plan, error) {
	c, err := compose(layers)
	if err != nil {
		return Plan{}, err
	}
	return c.Resolve(slots, alternatives)
}

// Resolve validates the composed bindings and retains the invocation's named presets.
func (c Composition) Resolve(slots []Slot, alternatives []Provider) (Plan, error) {
	layers := c.Layers
	p := Plan{index: make(map[string]int), presets: c.catalog}
	providers := make(map[string]Provider)
	hostNamespaces := make(map[string]bool)
	for i, s := range slots {
		if s.ID == "" || s.Kind == "" || s.Plugin == "" {
			return Plan{}, fmt.Errorf("incomplete plugin slot %q", s.ID)
		}
		if _, dup := p.index[s.ID]; dup {
			return Plan{}, fmt.Errorf("duplicate slot %q", s.ID)
		}
		if old, ok := providers[s.Plugin]; ok && old.Kind != s.Kind {
			return Plan{}, fmt.Errorf("plugin %q has conflicting contracts", s.Plugin)
		}
		impl := Provider{Name: s.Plugin, Kind: s.Kind}
		if s.DefaultProvider != nil {
			impl = *s.DefaultProvider
			if impl.Name != s.Plugin || impl.Kind != s.Kind {
				return Plan{}, fmt.Errorf("default provider does not match slot %q", s.ID)
			}
		}
		providers[s.Plugin] = impl
		namespace, _, _ := strings.Cut(s.ID, ".")
		hostNamespaces[strings.ToLower(namespace)] = true
		p.index[s.ID] = i
		p.rows = append(p.rows, Row{ID: s.ID, Kind: s.Kind, Plugin: s.Plugin, Enabled: true})
	}
	for _, impl := range alternatives {
		if impl.Name == "" || impl.Kind == "" {
			return Plan{}, fmt.Errorf("incomplete provider declaration")
		}
		if impl.Dynamic && impl.Kind != "service" {
			return Plan{}, fmt.Errorf("dynamic provider %q must implement a service", impl.Name)
		}
		if _, dup := providers[impl.Name]; dup {
			return Plan{}, fmt.Errorf("duplicate provider %q", impl.Name)
		}
		providers[impl.Name] = impl
	}
	for _, layer := range layers {
		for _, b := range layer.Plugins {
			i, ok := p.index[b.ID]
			if !ok {
				impl := providers[b.Plugin]
				if !impl.Dynamic {
					return Plan{}, fmt.Errorf("unknown plugin slot %q: new rows require a registered service provider", b.ID)
				}
				namespace, _, _ := strings.Cut(b.ID, ".")
				if !serviceIDPattern.MatchString(b.ID) || hostNamespaces[namespace] {
					return Plan{}, fmt.Errorf("invalid or reserved service ID %q", b.ID)
				}
				i = len(p.rows)
				p.index[b.ID] = i
				p.rows = append(p.rows, Row{ID: b.ID, Kind: impl.Kind, Plugin: impl.Name, Enabled: true})
			}
			r := &p.rows[i]
			if b.Plugin != "" && b.Plugin != r.Plugin {
				impl, ok := providers[b.Plugin]
				if !ok || impl.Kind != r.Kind || (i >= len(slots) && !impl.Dynamic) {
					return Plan{}, fmt.Errorf("slot %s requires a %s plugin, got %q", r.ID, r.Kind, b.Plugin)
				}
				r.Plugin, r.Config = b.Plugin, nil
			}
			if b.Enabled != nil {
				r.Enabled = *b.Enabled
			}
			if b.Config != nil {
				r.Config = bytes.Clone(b.Config)
			}
		}
	}
	for i, r := range p.rows {
		if i < len(slots) && !r.Enabled && !slots[i].Optional {
			return Plan{}, fmt.Errorf("required slot %q cannot be disabled", r.ID)
		}
		impl := providers[r.Plugin]
		p.rows[i].Requires = slices.Clone(impl.Requires)
		validate := impl.Validate
		if validate != nil {
			if err := validate(bytes.Clone(r.Config)); err != nil {
				return Plan{}, fmt.Errorf("config for %s (%s): %w", r.ID, r.Plugin, err)
			}
		} else if impl.ConfigRequires == nil && len(r.Config) != 0 && string(r.Config) != "{}" {
			return Plan{}, fmt.Errorf("plugin %q does not accept configuration", r.Plugin)
		}
		if impl.ConfigRequires != nil {
			deps, err := impl.ConfigRequires(bytes.Clone(r.Config))
			if err != nil {
				return Plan{}, fmt.Errorf("dependencies for %s (%s): %w", r.ID, r.Plugin, err)
			}
			p.rows[i].Requires = append(p.rows[i].Requires, deps...)
		}
	}
	return p, nil
}

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// A service instance is qualified by its namespace. Host-provided slot
// namespaces are reserved even when the requested ID differs from every slot.
var serviceIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$`)

// DecodeLayer parses one JSON object and rejects unknown fields.
func DecodeLayer(data []byte) (Layer, error) {
	var layer Layer
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 || trimmed[0] != '{' {
		return layer, fmt.Errorf("expected a profile object")
	}
	err := Decode(data, &layer)
	return layer, err
}

// LoadLayers reads only the user's harness directory and explicitly named
// overlay files. A project cannot opt itself into a provider or a bundle.
// Built-in templates are also patchable through profiles/<name>.json.
// Explicit preset selections apply after the profile and before home and CLI patches.
func LoadLayers(home, name string, templates map[string]Layer, overlays []string, installed func(string) (Layer, error), selected ...string) ([]Layer, error) {
	c, err := LoadComposition(home, name, templates, overlays, installed, selected...)
	return c.Layers, err
}

// LoadComposition retains the named declarations alongside the concrete root layers.
func LoadComposition(home, name string, templates map[string]Layer, overlays []string, installed func(string) (Layer, error), selected ...string) (Composition, error) {
	layers, err := loadLayers(home, name, templates, overlays, installed, selected...)
	if err != nil {
		return Composition{}, err
	}
	return compose(layers)
}

func loadLayers(home, name string, templates map[string]Layer, overlays []string, installed func(string) (Layer, error), selected ...string) ([]Layer, error) {
	if !namePattern.MatchString(name) || !filepath.IsLocal(name) {
		return nil, fmt.Errorf("invalid profile name %q", name)
	}
	var layers []Layer
	read := func(path string, optional bool) (Layer, error) {
		var layer Layer
		f, err := os.Open(path)
		if optional && os.IsNotExist(err) {
			return layer, nil
		}
		if err != nil {
			return layer, err
		}
		defer func() { _ = f.Close() }()
		const limit = 1 << 20
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			return layer, err
		}
		if len(data) > limit {
			return layer, fmt.Errorf("%s: profile exceeds 1 MiB", path)
		}
		layer, err = DecodeLayer(data)
		if err != nil {
			return layer, fmt.Errorf("%s: %w", path, err)
		}
		return layer, nil
	}
	expanded := 0
	var expand func(Layer, []string) error
	expand = func(layer Layer, stack []string) error {
		expanded++
		if len(stack) > 32 || expanded > 256 {
			return fmt.Errorf("profile exceeds bundle expansion limit")
		}
		for _, name := range layer.Bundles {
			base, packaged := strings.CutPrefix(name, "plugin:")
			if !namePattern.MatchString(base) || !filepath.IsLocal(base) {
				return fmt.Errorf("invalid bundle name %q", name)
			}
			if slices.Contains(stack, name) {
				return fmt.Errorf("bundle cycle: %s", strings.Join(append(slices.Clone(stack), name), " -> "))
			}
			var child Layer
			var err error
			if packaged {
				if installed == nil {
					return fmt.Errorf("installed bundle %q is unavailable", base)
				}
				child, err = installed(base)
			} else {
				child, err = read(filepath.Join(home, "bundles", name+".json"), false)
			}
			if err != nil {
				return err
			}
			if err := expand(child, append(stack, name)); err != nil {
				return err
			}
		}
		layers = append(layers, layer)
		return nil
	}
	template, builtin := templates[name]
	if err := expand(template, nil); err != nil {
		return nil, err
	}
	layer, err := read(filepath.Join(home, "profiles", name+".json"), builtin)
	if err != nil {
		if !builtin && os.IsNotExist(err) {
			return nil, fmt.Errorf("unknown harness profile %q: %w", name, fs.ErrNotExist)
		}
		return nil, err
	}
	if err := expand(layer, nil); err != nil {
		return nil, err
	}
	if len(selected) != 0 {
		layers = append(layers, Layer{Use: selected})
	}
	homePatch := filepath.Join(home, "patch.json")
	for i, path := range append([]string{homePatch}, overlays...) {
		layer, err := read(path, i == 0)
		if err != nil {
			return nil, err
		}
		if err := expand(layer, nil); err != nil {
			return nil, err
		}
	}
	return layers, nil
}
