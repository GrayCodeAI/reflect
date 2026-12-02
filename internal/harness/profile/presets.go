package profile

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Preset declares reusable bindings. A later declaration of the same name
// patches its rows by ID. An explicit use list replaces the inherited list.
type Preset struct {
	Use     []string  `json:"use,omitempty"`
	Plugins []Binding `json:"plugins,omitempty"`
}

const (
	maxPresetDepth      = 32
	maxPresetExpansions = 256
	maxPresetBindings   = 1 << 16
)

// presetRows keeps first insertion order when a later declaration patches a row.
type presetRows struct {
	rows  []Binding
	index map[string]int
}

func (r *presetRows) patch(b Binding) {
	i, ok := r.index[b.ID]
	if !ok {
		r.index[b.ID] = len(r.rows)
		r.rows = append(r.rows, b)
		return
	}
	row := &r.rows[i]
	if b.Plugin != "" && b.Plugin != row.Plugin {
		row.Plugin, row.Config = b.Plugin, nil
	}
	if b.Config != nil {
		row.Config = b.Config
	}
	if b.Enabled != nil {
		row.Enabled = b.Enabled
	}
}

type presetDefinition struct {
	use     []string
	plugins [][]Binding
}

type presetCatalog map[string]*presetDefinition

func collectPresets(layers []Layer) (presetCatalog, error) {
	catalog := make(presetCatalog)
	for _, layer := range layers {
		for _, name := range slices.Sorted(maps.Keys(layer.Presets)) {
			if !namePattern.MatchString(name) {
				return nil, fmt.Errorf("invalid preset name %q", name)
			}
			d := catalog[name]
			if d == nil {
				if len(catalog) >= maxPresetExpansions {
					return nil, fmt.Errorf("profile exceeds preset declaration limit")
				}
				d = &presetDefinition{}
				catalog[name] = d
			}
			patch := layer.Presets[name]
			if patch.Use != nil {
				d.use = slices.Clone(patch.Use)
			}
			for _, b := range patch.Plugins {
				if b.ID == "" {
					return nil, fmt.Errorf("preset %q has a plugin binding without an id", name)
				}
			}
			d.plugins = append(d.plugins, cloneBindings(patch.Plugins))
		}
	}
	return catalog, nil
}

// Check every declaration, including dormant ones, without looking up any
// providers. Cache subtree heights so a shared preset is checked only once.
func (c presetCatalog) validate(name string, path []string, heights map[string]int) (int, error) {
	if !namePattern.MatchString(name) {
		return 0, fmt.Errorf("invalid preset name %q", name)
	}
	d := c[name]
	if d == nil {
		return 0, fmt.Errorf("unknown preset %q", name)
	}
	if slices.Contains(path, name) {
		return 0, fmt.Errorf("preset cycle: %s", strings.Join(append(path, name), " -> "))
	}
	if len(path) >= maxPresetDepth || len(path)+heights[name] > maxPresetDepth {
		return 0, fmt.Errorf("profile exceeds preset nesting limit at %q", name)
	}
	if height := heights[name]; height != 0 {
		return height, nil
	}
	path = append(path, name)
	height := 1
	for _, child := range d.use {
		childHeight, err := c.validate(child, path, heights)
		if err != nil {
			return 0, err
		}
		height = max(height, 1+childHeight)
	}
	heights[name] = height
	return height, nil
}

type presetExpansion struct {
	catalog         presetCatalog
	visits, patches int
}

func (e *presetExpansion) apply(name string, rows *presetRows) error {
	e.visits++
	if e.visits > maxPresetExpansions {
		return fmt.Errorf("profile exceeds preset expansion limit")
	}
	d := e.catalog[name]
	for _, child := range d.use {
		if err := e.apply(child, rows); err != nil {
			return err
		}
	}
	for _, bindings := range d.plugins {
		e.patches += len(bindings)
		if e.patches > maxPresetBindings {
			return fmt.Errorf("profile exceeds preset binding limit")
		}
		for _, b := range bindings {
			rows.patch(b)
		}
	}
	return nil
}

// Collect the complete declarations first: a patch in a later file can change
// the contents of a preset selected in an earlier one. Only effective selected
// rows reach provider discovery and resolution.
type Composition struct {
	Layers  []Layer
	catalog presetCatalog
}

func cloneBindings(in []Binding) []Binding {
	out := slices.Clone(in)
	for i, b := range out {
		out[i].Config = bytes.Clone(b.Config)
		if b.Enabled != nil {
			value := *b.Enabled
			out[i].Enabled = &value
		}
	}
	return out
}

// PresetBindings returns the ordered, effective rows inside one declared preset.
// It neither starts providers nor implicitly loads additional bundles.
func (p Plan) PresetBindings(name string) ([]Binding, error) {
	if !namePattern.MatchString(name) || p.presets[name] == nil {
		return nil, fmt.Errorf("unknown harness preset %q", name)
	}
	rows := presetRows{index: make(map[string]int)}
	expansion := presetExpansion{catalog: p.presets}
	if err := expansion.apply(name, &rows); err != nil {
		return nil, err
	}
	return cloneBindings(rows.rows), nil
}

func compose(layers []Layer) (Composition, error) {
	if !slices.ContainsFunc(layers, func(l Layer) bool { return len(l.Use) > 0 || len(l.Presets) > 0 }) {
		return Composition{Layers: layers}, nil
	}
	catalog, err := collectPresets(layers)
	if err != nil {
		return Composition{}, err
	}
	heights := make(map[string]int)
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if _, err := catalog.validate(name, nil, heights); err != nil {
			return Composition{}, err
		}
	}
	expansion := presetExpansion{catalog: catalog}
	out := slices.Clone(layers)
	for i, l := range layers {
		if len(l.Use) != 0 {
			rows := presetRows{index: make(map[string]int)}
			for _, name := range l.Use {
				if _, err := catalog.validate(name, nil, heights); err != nil {
					return Composition{}, err
				}
				if err := expansion.apply(name, &rows); err != nil {
					return Composition{}, err
				}
			}
			out[i].Plugins = append(rows.rows, l.Plugins...)
		}
		out[i].Presets, out[i].Use = nil, nil
	}
	return Composition{Layers: out, catalog: catalog}, nil
}
