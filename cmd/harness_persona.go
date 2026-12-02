package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/harness/services"
	"github.com/GrayCodeAI/reflect/internal/multiagent/agents"
)

// Child selection only reads the invocation's admitted preset declarations.
// Filesystem grants, tool implementations and hooks are inherited.
func childPersonaResolver(plan profile.Plan, owner *services.Runtime) engine.ChildPersonaResolver {
	return func(ctx context.Context, name string) (engine.ChildPersona, error) {
		registry := agents.NewPersonaRegistry("")
		if err := registry.LoadAll(); err != nil {
			return engine.ChildPersona{}, err
		}
		def, err := registry.Get(name)
		if err != nil {
			if _, err := registry.LoadYAMLInto(registry.Dir, false); err != nil {
				return engine.ChildPersona{}, err
			}
			def, err = registry.Get(name)
			if err != nil {
				return engine.ChildPersona{}, err
			}
		}
		child := engine.ChildPersona{
			Preset: def.Preset, Prompt: agents.BuildSystemPrompt(def, ""), Allow: slices.Clone(def.Tools),
			Exclude: slices.Clone(def.ExcludedTools), ReadOnly: def.ReadOnly,
		}
		if def.Preset == "" {
			return child, nil
		}
		rows, err := plan.PresetBindings(def.Preset)
		if err != nil {
			return engine.ChildPersona{}, fmt.Errorf("persona %q: %w", name, err)
		}
		var serviceConfig json.RawMessage
		known := make(map[string]string)
		for _, row := range plan.Rows() {
			known[row.ID] = row.Kind
		}
		for _, b := range rows {
			toolName, isTool := strings.CutPrefix(b.ID, "tool.")
			switch {
			case (b.ID == "model" || b.ID == "loop") && (b.Enabled == nil || *b.Enabled):
				provider, err := childExecutionBinding(plan, b)
				if err != nil {
					return engine.ChildPersona{}, fmt.Errorf("persona %q: %w", name, err)
				}
				if b.ID == "model" {
					child.Model = &provider
				} else {
					child.Loop = &provider
				}
			case isTool && known[b.ID] != "" && b.Plugin == "" && b.Config == nil && b.Enabled != nil:
				if !*b.Enabled {
					child.Exclude = append(child.Exclude, toolName)
				}
			case b.ID == "tools" && b.Plugin == "tools.empty" && b.Config == nil && (b.Enabled == nil || *b.Enabled):
				child.NoTools = true
			case b.ID == "prompt" && b.Plugin == "prompt.text" && (b.Enabled == nil || *b.Enabled):
				if err := validatePrompt(b.Config); err != nil {
					return engine.ChildPersona{}, err
				}
				var cfg promptConfig
				if err := profile.Decode(b.Config, &cfg); err != nil {
					return engine.ChildPersona{}, err
				}
				child.Prompt += "\n\n" + cfg.Text
			case b.ID == "prompt" && b.Plugin == "prompt.service" && (b.Enabled == nil || *b.Enabled):
				serviceConfig = b.Config
				if len(serviceConfig) == 0 {
					return engine.ChildPersona{}, fmt.Errorf("persona %q: missing prompt.service config", name)
				}
			default:
				return engine.ChildPersona{}, fmt.Errorf("persona %q: row %q is unsupported in a child preset", name, b.ID)
			}
		}
		if serviceConfig != nil {
			return bindChildPrompt(ctx, owner, child, serviceConfig)
		}
		return child, nil
	}
}

// Child presets are operator declarations. Only the invocation can set up
// mutable host plugins. A child can reuse their active binding and config.
func childExecutionBinding(plan profile.Plan, b profile.Binding) (engine.HarnessPlugin, error) {
	name := b.Plugin
	if name == "" {
		name = plan.Choice(b.ID)
	}
	if name == "model.command" && b.ID == "model" {
		config := b.Config
		if config == nil && name == plan.Choice(b.ID) {
			config = plan.Config(b.ID)
		}
		return commandModelPlugin(config)
	}
	if name == "model.relay" && name != plan.Choice(b.ID) {
		return engine.HarnessPlugin{}, fmt.Errorf("model.relay requires a Relay host transport in the invocation")
	}
	provider, err := engine.ChildExecutionProvider(b.ID, name, nativeHarnessPlugins())
	if err != nil {
		return provider, err
	}
	if provider.Setup != nil || len(provider.Requires) > 0 || provider.ValidateConfig != nil {
		if name != plan.Choice(b.ID) || (b.Config != nil && !bytes.Equal(b.Config, plan.Config(b.ID))) {
			return provider, fmt.Errorf("provider %q requires its invocation binding and configuration", name)
		}
	} else if b.Config != nil && string(b.Config) != "{}" {
		return provider, fmt.Errorf("provider %q does not accept configuration", name)
	}
	return provider, nil
}

func bindChildPrompt(ctx context.Context, owner *services.Runtime, child engine.ChildPersona, cfg json.RawMessage) (engine.ChildPersona, error) {
	if owner == nil {
		return engine.ChildPersona{}, fmt.Errorf("persona prompt requires a mounted service runtime")
	}
	imports, err := servicePromptDependencies(cfg)
	if err != nil {
		return engine.ChildPersona{}, err
	}
	if err := ctx.Err(); err != nil {
		return engine.ChildPersona{}, err
	}
	provider := newServicePrompt()
	realm, err := owner.MountRealm("child-"+rand.Text(), imports, services.Spec{
		ID: "prompt", Requires: imports, Config: cfg, Start: func(ctx context.Context, scope *services.Scope) (any, error) {
			return nil, provider.Setup(ctx, scope)
		},
	})
	if err != nil {
		return engine.ChildPersona{}, err
	}
	text, err := provider.Prompt(ctx, engine.PromptContext{})
	if err != nil {
		_ = realm.Close()
		return engine.ChildPersona{}, err
	}
	child.Prompt += "\n\n" + text
	child.Close = realm.Close
	return child, nil
}
