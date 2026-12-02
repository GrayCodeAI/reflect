package cmd

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
)

type nativeCatalog struct {
	plugins   []engine.HarnessPlugin
	providers []profile.Provider
	prompts   map[string]engine.PromptProvider
	tools     map[string]engine.ToolsProvider
}

func nativeHarnessPrompt(name string) engine.PromptProvider {
	if catalog := nativeRegistry.Load(); catalog != nil {
		return catalog.prompts[name]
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
		for _, plugin := range registered.plugins {
			if plugin.Name == name && plugin.Model != nil {
				return true
			}
		}
	}
	return false
}

// Execute runs the standard Reflect command line.
func Execute() error { return ExecuteWithHarnessPlugins() }

// ExecuteWithHarnessPlugins registers trusted native providers for one CLI
// invocation. The singleton Cobra command tree supports one active invocation.
func ExecuteWithHarnessPlugins(plugins ...engine.HarnessPlugin) error {
	return withNativeHarness(plugins, executeRoot)
}

func withNativeHarness(plugins []engine.HarnessPlugin, run func() error) error {
	if !nativeInvocation.TryLock() {
		return fmt.Errorf("a Reflect command invocation is already active")
	}
	defer nativeInvocation.Unlock()
	if len(plugins) == 0 {
		return run()
	}

	catalog := &nativeCatalog{prompts: make(map[string]engine.PromptProvider), tools: make(map[string]engine.ToolsProvider)}
	names := map[string]bool{"model.command": true, "prompt.reflect": true, "prompt.text": true, "tools.standard": true, "tools.empty": true}
	for _, slot := range engine.HarnessSlots() {
		names[slot.Plugin] = true
	}
	for _, provider := range engine.HarnessAlternatives() {
		names[provider.Name] = true
	}
	for _, plugin := range plugins {
		provider, err := plugin.Provider()
		if err != nil {
			return err
		}
		if names[provider.Name] {
			return fmt.Errorf("duplicate native harness plugin %q", provider.Name)
		}
		names[provider.Name] = true
		catalog.providers = append(catalog.providers, provider)
		switch {
		case plugin.Prompt != nil:
			catalog.prompts[plugin.Name] = plugin.Prompt
		case plugin.Tools != nil:
			catalog.tools[plugin.Name] = plugin.Tools
		default:
			catalog.plugins = append(catalog.plugins, plugin)
		}
	}
	nativeRegistry.Store(catalog)
	defer nativeRegistry.Store(nil)
	return run()
}
