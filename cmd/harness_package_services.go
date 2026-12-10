package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/GrayCodeAI/reflect/internal/engine"
	reflectenv "github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/harness/commandservice"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
	"github.com/GrayCodeAI/reflect/internal/plugin"
)

// Only inspect packages explicitly referenced by these profile layers.
func packageServicePlugins(layers []profile.Layer, recovering bool) ([]engine.HarnessPlugin, error) {
	var packages, selected []string
	for _, layer := range layers {
		for _, binding := range layer.Plugins {
			if name, ok := strings.CutPrefix(binding.Plugin, "package."); ok {
				point := strings.LastIndexByte(name, '.')
				if point <= 0 || point == len(name)-1 {
					return nil, fmt.Errorf("invalid package service %q: expected package.NAME.SERVICE", binding.Plugin)
				}
				if !slices.Contains(selected, binding.Plugin) {
					selected = append(selected, binding.Plugin)
				}
				if pkg := name[:point]; !slices.Contains(packages, pkg) {
					packages = append(packages, pkg)
				}
			}
		}
	}
	if len(packages) == 0 {
		return nil, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	declarations, err := plugin.InstalledServices(cwd, packages...)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	out := make([]engine.HarnessPlugin, 0, len(declarations))
	for _, d := range declarations {
		if !slices.Contains(selected, d.Name) {
			continue
		}
		found[d.Name] = true
		out = append(out, engine.HarnessPlugin{
			Name: d.Name, Requires: d.Requires, ValidateConfig: validatePackageServiceConfig,
			// Plugin package executables are extension subprocesses:
			// allowlisted env only, no parent secrets.
			Service: commandservice.FactoryWithEnv(d.Executable, d.Args, d.Requires, d.StopArgs, reflectenv.ExtensionEnv()),
		})
	}
	for _, name := range selected {
		if found[name] {
			continue
		}
		unavailable := fmt.Errorf("%w: %q requires an active, visible package declaring that service", plugin.ErrBundleUnavailable, name)
		if !recovering {
			return nil, unavailable
		}
		// An operator may be installing the package required by their home
		// profile. Preserve its rows for validation; management never starts them.
		out = append(out, engine.HarnessPlugin{Name: name, ValidateConfig: validatePackageServiceConfig, Service: func(context.Context, *services.Scope) (any, error) { return nil, unavailable }})
	}
	return out, nil
}

func validatePackageServiceConfig(raw json.RawMessage) error {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || b[0] == '{' {
		return nil
	}
	return fmt.Errorf("expected service configuration object")
}

func servicePromptDependencies(raw json.RawMessage) ([]string, error) {
	var cfg struct {
		Service string `json:"service"`
	}
	if err := profile.Decode(raw, &cfg); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Service) == "" {
		return nil, fmt.Errorf("expected a service row ID")
	}
	return []string{cfg.Service}, nil
}

// Each invocation owns its prompt reference. The dependency stays live for
// all sessions using this prompt until the invocation releases it.
func newServicePrompt() engine.HarnessPlugin {
	var prompt atomic.Pointer[string]
	return engine.HarnessPlugin{
		Name: "prompt.service",
		Setup: func(_ context.Context, scope *services.Scope) error {
			ids, err := servicePromptDependencies(scope.Config())
			if err != nil {
				return err
			}
			value, ok := scope.Lookup(ids[0])
			if !ok {
				return fmt.Errorf("service %q is unavailable", ids[0])
			}
			var text string
			switch v := value.(type) {
			case string:
				text = v
			case json.RawMessage:
				if err := json.Unmarshal(v, &text); err != nil {
					return fmt.Errorf("service %q must supply a prompt string: %w", ids[0], err)
				}
			default:
				return fmt.Errorf("service %q must supply a prompt string", ids[0])
			}
			if strings.TrimSpace(text) == "" {
				return fmt.Errorf("service %q supplied an empty prompt", ids[0])
			}
			prompt.Store(&text)
			return scope.OnClose(func() error { prompt.Store(nil); return nil })
		},
		Prompt: func(context.Context, engine.PromptContext) (string, error) {
			if text := prompt.Load(); text != nil {
				return *text, nil
			}
			return "", fmt.Errorf("prompt service is inactive")
		},
	}
}
