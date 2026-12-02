package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/GrayCodeAI/reflect/internal/engine"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/provider/commandmodel"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/spf13/cobra"
)

var (
	harnessProfile string
	harnessPatches []string
	dumpHarness    bool
	harnessRoot    *cobra.Command
	mountedHarness atomic.Pointer[profile.Plan]
)

func init() {
	harnessRoot = rootCmd
	rootCmd.PersistentFlags().StringVar(&harnessProfile, "profile", "", "Harness profile name (default: REFLECT_PROFILE or default)")
	rootCmd.PersistentFlags().StringArrayVar(&harnessPatches, "patch", nil, "Apply a harness profile patch from a JSON file (repeatable)")
	rootCmd.Flags().BoolVar(&dumpHarness, "dump-config", false, "Print the resolved harness plugin tree and exit")
	pluginCmd.AddCommand(&cobra.Command{
		Use: "tree", Short: "Print the resolved harness plugin tree as JSON", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return printHarnessPlan(cmd) },
	})
}

func harnessName() string {
	return firstNonEmptyTrimmed(harnessProfile, os.Getenv("REFLECT_PROFILE"), "default")
}

func fixedSlot(id string) profile.Slot {
	return profile.Slot{ID: id, Kind: id, Plugin: "builtin." + id, Optional: true}
}

type promptConfig struct {
	Text string `json:"text"`
}

func validatePrompt(raw json.RawMessage) error {
	var cfg promptConfig
	if err := profile.Decode(raw, &cfg); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.Text) == "" {
		return fmt.Errorf("expected nonempty text")
	}
	return nil
}

func commandModel(raw json.RawMessage) (commandmodel.Config, error) {
	var cfg commandmodel.Config
	if err := profile.Decode(raw, &cfg); err != nil {
		return cfg, err
	}
	return cfg, cfg.Validate()
}

func resolveHarnessPlan() (profile.Plan, error) {
	return resolveHarnessPlanWith(installedHarnessBundle)
}

func resolveHarnessPlanWith(loadBundle func(string) (profile.Layer, error)) (profile.Plan, error) {
	slots := engine.HarnessSlots()
	slots = append(slots, toolPluginSlots()...)
	slots = append(slots, profile.Slot{ID: "prompt", Kind: "prompt", Plugin: "prompt.reflect"})
	for _, id := range []string{"extensions.commands", "extensions.hooks", "extensions.skill-invocations", "snapshots.git", "memory.project"} {
		slots = append(slots, fixedSlot(id))
	}
	if harnessRoot != nil {
		for _, cmd := range harnessRoot.Commands() {
			if cmd.Name() != "help" && cmd.Name() != "completion" {
				slots = append(slots, fixedSlot("command."+cmd.Name()))
			}
		}
	}
	for _, cmd := range subcommandRegistry.All() {
		slots = append(slots, fixedSlot("slash."+cmd.Name()))
	}
	alternatives := append(engine.HarnessAlternatives(), toolPluginAlternatives()...)
	alternatives = append(alternatives, nativeHarnessProviders()...)
	alternatives = append(alternatives, profile.Provider{Name: "prompt.text", Kind: "prompt", Validate: validatePrompt},
		profile.Provider{Name: "model.command", Kind: "model", Validate: func(raw json.RawMessage) error { _, err := commandModel(raw); return err }})
	off := false
	minimal := []profile.Binding{
		{ID: "tools", Plugin: "tools.empty"},
		{ID: "loop", Plugin: "loop.chat"},
		{ID: "extensions.commands", Enabled: &off},
		{ID: "extensions.hooks", Enabled: &off},
		{ID: "extensions.skill-invocations", Enabled: &off},
		{ID: "snapshots.git", Enabled: &off},
		{ID: "memory.project", Enabled: &off},
	}
	templates := map[string]profile.Layer{
		"default": {}, "minimal": {Plugins: minimal},
		"offline": {Plugins: append(append([]profile.Binding{}, minimal...), profile.Binding{ID: "model", Plugin: "model.offline"})},
	}
	layers, err := profile.LoadLayers(filepath.Join(storage.ConfigDir(), "harness"), harnessName(), templates, harnessPatches, loadBundle)
	if err != nil {
		return profile.Plan{}, err
	}
	return profile.Resolve(slots, alternatives, layers)
}

func activeHarnessPlan() (profile.Plan, error) {
	if plan := mountedHarness.Load(); plan != nil {
		return *plan, nil
	}
	return resolveHarnessPlan()
}

func prepareHarness(cmd *cobra.Command) error {
	loadBundle := installedHarnessBundle
	// A freshly restored profile may reference a package the operator is
	// installing or reactivating. Only management can omit unavailable bundles.
	if cmd.CommandPath() == "reflect plugin activate" || cmd.CommandPath() == "reflect plugin install" || cmd.CommandPath() == "reflect plugin marketplace install" {
		loadBundle = func(name string) (profile.Layer, error) {
			layer, err := installedHarnessBundle(name)
			if errors.Is(err, plugin.ErrBundleUnavailable) {
				return profile.Layer{}, nil
			}
			return layer, err
		}
	}
	plan, err := resolveHarnessPlanWith(loadBundle)
	if err != nil {
		return fmt.Errorf("harness profile %q: %w", harnessName(), err)
	}
	return mountCommandHarness(cmd, plan)
}

func harnessCommandEnabled(cmd *cobra.Command, plan *profile.Plan) bool {
	if plan == nil {
		return true
	}
	top := cmd
	for top.Parent() != nil && top.Parent().Parent() != nil {
		top = top.Parent()
	}
	return top.Parent() == nil || top.Name() == "help" || top.Name() == "completion" || strings.HasPrefix(top.Name(), "__complete") || plan.Enabled("command."+top.Name())
}

func mountCommandHarness(cmd *cobra.Command, plan profile.Plan) error {
	if !harnessCommandEnabled(cmd, &plan) {
		return fmt.Errorf("command %q is disabled by harness profile %q", cmd.CommandPath(), harnessName())
	}
	mountedHarness.Store(&plan)
	return nil
}

func printHarnessPlan(cmd *cobra.Command) error {
	p, err := activeHarnessPlan()
	if err != nil {
		return err
	}
	rows := p.Rows()
	if p.Choice("tools") != "tools.standard" {
		for i := range rows {
			if strings.HasPrefix(rows[i].ID, "tool.") || strings.HasPrefix(rows[i].ID, "tools.") {
				rows[i].Enabled = false
			}
		}
	}
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(struct {
		Profile string        `json:"profile"`
		Plugins []profile.Row `json:"plugins"`
	}{harnessName(), rows})
}

func harnessEnabled(id string) bool {
	p := mountedHarness.Load()
	return p == nil || p.Enabled(id)
}

func harnessModelPlugins(p profile.Plan) ([]engine.HarnessPlugin, error) {
	plugins := nativeHarnessPlugins()
	if p.Choice("model") != "model.command" {
		return plugins, nil
	}
	cfg, err := commandModel(p.Config("model"))
	if err != nil {
		return nil, err
	}
	return append(plugins, engine.HarnessPlugin{Name: "model.command", Model: func(engine.ModelBinding) engine.ModelBinding {
		return engine.ModelBinding{Client: &commandmodel.Client{Config: cfg}, Provider: "command", Model: cfg.Model}
	}}), nil
}

func applySessionHarness(s *engine.Session, p profile.Plan) error {
	plugins, err := harnessModelPlugins(p)
	if err != nil {
		return err
	}
	if err := engine.ApplyHarnessPlan(s, p, plugins...); err != nil {
		return err
	}
	if fixedSystemPrompt(p) {
		s.SetFixedSystemPrompt(s.Persistence().System())
	}
	s.SetSkillInvocationsEnabled(p.Enabled("extensions.skill-invocations"))
	return nil
}

func fixedSystemPrompt(p profile.Plan) bool {
	name := p.Choice("prompt")
	return (name != "" && name != "prompt.reflect") || explicitSystemPrompt() || systemPromptFile != ""
}

func profilePrompt(ctx context.Context, p profile.Plan, input engine.PromptContext, fallback func() string) (string, error) {
	name := p.Choice("prompt")
	switch name {
	case "", "prompt.reflect":
		return fallback(), nil
	case "prompt.text":
		var cfg promptConfig
		if err := json.Unmarshal(p.Config("prompt"), &cfg); err != nil {
			return "", err
		}
		return cfg.Text, nil
	default:
		build := nativeHarnessPrompt(name)
		if build == nil {
			return "", fmt.Errorf("unknown native prompt provider %q", name)
		}
		text, err := build(ctx, input)
		if err != nil {
			return "", fmt.Errorf("prompt provider %s: %w", name, err)
		}
		return text, nil
	}
}

func customHarnessBackend(p profile.Plan) (engine.ChatClient, string, string, error) {
	switch p.Choice("model") {
	case "model.offline":
		return engine.OfflineChatClient(), "offline", "diagnostic", nil
	case "model.command":
		cfg, err := commandModel(p.Config("model"))
		if err != nil {
			return nil, "", "", err
		}
		return &commandmodel.Client{Config: cfg}, "command", cfg.Model, nil
	default:
		if name := p.Choice("model"); nativeHarnessModel(name) {
			// The session mount calls the native factory once with this initial binding.
			return engine.NewUnavailableChatClient(fmt.Errorf("model %q has not been mounted", name)), name, name, nil
		}
		return nil, "", "", fmt.Errorf("no custom model binding for %q", p.Choice("model"))
	}
}

func usingRelayModel() bool {
	p := mountedHarness.Load()
	return p == nil || p.Choice("model") == "model.relay"
}

// Installed bundles can name their own model executable relative to the
// package root. Resolve symlinks before using the path in the validated plan.
func installedHarnessBundle(name string) (profile.Layer, error) {
	var layer profile.Layer
	cwd, err := os.Getwd()
	if err != nil {
		return layer, err
	}
	data, root, err := plugin.InstalledProfileBundle(cwd, name)
	if err != nil {
		return layer, err
	}
	layer, err = profile.DecodeLayer(data)
	if err != nil {
		return layer, fmt.Errorf("bundle %q: %w", name, err)
	}
	for i, binding := range layer.Plugins {
		if binding.ID != "model" || binding.Plugin != "model.command" || binding.Config == nil {
			continue
		}
		var cfg commandmodel.Config
		if err := profile.Decode(binding.Config, &cfg); err != nil {
			return layer, err
		}
		relative, packaged := strings.CutPrefix(cfg.Executable, "${plugin_root}/")
		if !packaged {
			continue
		}
		if !filepath.IsLocal(relative) {
			return layer, fmt.Errorf("bundle %q: invalid package executable %q", name, relative)
		}
		path, err := filepath.EvalSymlinks(filepath.Join(root, relative))
		if err != nil {
			return layer, err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(rel) {
			return layer, fmt.Errorf("bundle %q: executable escapes package", name)
		}
		cfg.Executable = path
		layer.Plugins[i].Config, err = json.Marshal(cfg)
		if err != nil {
			return layer, err
		}
	}
	return layer, nil
}

func installedRuntimeComponents() plugin.RuntimeComponents {
	return plugin.RuntimeComponents{Commands: harnessEnabled("extensions.commands"), Hooks: harnessEnabled("extensions.hooks"), Skills: harnessEnabled("extensions.skill-invocations")}
}
