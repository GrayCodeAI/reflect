package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
)

type nativeCatalog struct {
	commandDefaults map[string]profile.Provider
	plugins         []engine.HarnessPlugin
	providers       []profile.Provider
	definitions     map[string]engine.HarnessPlugin
	runtime         atomic.Pointer[services.Runtime]
}

func nativeHarnessPrompt(name string) engine.PromptProvider {
	if catalog := nativeRegistry.Load(); catalog != nil {
		return catalog.definitions[name].Prompt
	}
	return nil
}

var (
	nativeInvocation sync.Mutex
	nativeRegistry   atomic.Pointer[nativeCatalog]
)

func nativeHarnessPlugins() []engine.HarnessPlugin {
	if registered := nativeRegistry.Load(); registered != nil {
		return slices.Clone(registered.plugins)
	}
	return nil
}

func nativeHarnessProviders() []profile.Provider {
	if registered := nativeRegistry.Load(); registered != nil {
		return slices.Clone(registered.providers)
	}
	return nil
}

func nativeHarnessModel(name string) bool {
	if registered := nativeRegistry.Load(); registered != nil {
		return registered.definitions[name].Model != nil
	}
	return false
}

// Execute runs the standard Reflect command line.
func Execute() error { return ExecuteWithHarnessPlugins() }

// ExecuteWithHarnessPlugins registers trusted native providers for one CLI
// invocation. The singleton Cobra command tree supports one active invocation.
func ExecuteWithHarnessPlugins(plugins ...engine.HarnessPlugin) error {
	return withNativeHarness(plugins, func() error {
		// The Cobra tree is shared across calls. Restore the profile selection so
		// a subsequent invocation cannot start services from a previous overlay.
		name, patches, presets, dump := harnessProfile, slices.Clone(harnessPatches), slices.Clone(harnessPresets), dumpHarness
		profileFlag, patchFlag := harnessRoot.PersistentFlags().Lookup("profile"), harnessRoot.PersistentFlags().Lookup("patch")
		presetFlag := harnessRoot.PersistentFlags().Lookup("preset")
		presetChanged := presetFlag.Changed
		dumpFlag := harnessRoot.Flags().Lookup("dump-config")
		nameChanged, patchesChanged, dumpChanged := profileFlag.Changed, patchFlag.Changed, dumpFlag.Changed
		defer func() {
			harnessProfile, harnessPatches, harnessPresets, dumpHarness = name, patches, presets, dump
			presetFlag.Changed = presetChanged
			profileFlag.Changed, patchFlag.Changed, dumpFlag.Changed = nameChanged, patchesChanged, dumpChanged
		}()
		watchFlag := webCmd.Flags().Lookup("watch-profile")
		watchValue, watchChanged := watchFlag.Value.String(), watchFlag.Changed
		defer func() { _ = watchFlag.Value.Set(watchValue); watchFlag.Changed = watchChanged }()
		return executeRoot()
	})
}

func withNativeHarness(plugins []engine.HarnessPlugin, run func() error) (runErr error) {
	if !nativeInvocation.TryLock() {
		return fmt.Errorf("a Reflect command invocation is already active")
	}
	defer nativeInvocation.Unlock()
	catalog := &nativeCatalog{definitions: map[string]engine.HarnessPlugin{"prompt.service": newServicePrompt()}}
	names := map[string]bool{"document.local": true, "tools.ssh": true, "program.off": true, "program.wasm": true, "shell.settings": true, "shell.sandbox": true, "shell.e2b": true, "app.cli": true, "app.web": true, "app.acp": true, "app.headless": true, "model.command": true, "prompt.reflect": true, "prompt.text": true, "prompt.service": true, "tools.standard": true, "tools.empty": true}
	for _, slot := range engine.HarnessSlots() {
		names[slot.Plugin] = true
	}
	for _, provider := range engine.HarnessAlternatives() {
		names[provider.Name] = true
	}
	for _, plugin := range plugins {
		plugin.Requires = slices.Clone(plugin.Requires)
		provider, err := plugin.Provider()
		if err != nil {
			return err
		}
		if strings.HasPrefix(provider.Name, "package.") {
			return fmt.Errorf("provider name %q is reserved for installed packages", provider.Name)
		}
		if names[provider.Name] {
			return fmt.Errorf("duplicate native harness plugin %q", provider.Name)
		}
		names[provider.Name] = true
		catalog.providers = append(catalog.providers, provider)
		catalog.definitions[plugin.Name] = plugin
		if plugin.Title != nil || plugin.Model != nil || plugin.Loop != nil || plugin.Journal != nil {
			catalog.plugins = append(catalog.plugins, plugin)
		}
	}
	cleanupCommands, err := registerHarnessCommands(catalog, plugins)
	if err != nil {
		return err
	}
	defer cleanupCommands()
	nativeRegistry.Store(catalog)
	defer nativeRegistry.Store(nil)
	defer func() {
		if runtime := catalog.runtime.Load(); runtime != nil {
			if err := runtime.Close(); err != nil {
				runErr = errors.Join(runErr, err)
			}
		}
	}()
	return run()
}

// serviceSpecs describes only selected native plugins. Dependencies refer to
// generic service rows, so their value has an explicit owner and lifetime.
func nativeServiceSpecs(plan profile.Plan, definitions map[string]engine.HarnessPlugin) ([]services.Spec, error) {
	if len(definitions) == 0 {
		return nil, nil
	}
	var specs []services.Spec
	for _, row := range plan.Rows() {
		impl, registered := definitions[row.Plugin]
		if !row.Enabled || !registered || (impl.Service == nil && impl.Setup == nil && len(row.Requires) == 0) {
			continue
		}
		for _, dependency := range row.Requires {
			if dependencyImpl, ok := definitions[plan.Choice(dependency)]; !ok || dependencyImpl.Service == nil {
				return nil, fmt.Errorf("plugin row %q requires unavailable service %q", row.ID, dependency)
			}
		}
		specs = append(specs, services.Spec{
			ID: row.ID, Requires: row.Requires, Config: row.Config,
			Start: func(ctx context.Context, scope *services.Scope) (any, error) {
				if impl.Setup != nil {
					if err := impl.Setup(ctx, scope); err != nil {
						return nil, err
					}
				}
				if impl.Service != nil {
					return impl.Service(ctx, scope)
				}
				return nil, nil
			},
		})
	}
	return specs, nil
}
