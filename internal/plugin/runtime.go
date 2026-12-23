package plugin

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	reflectenv "github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/hooks"
	"github.com/GrayCodeAI/reflect/internal/procgroup"
)

// Runtime manages loaded plugins and their execution.
type Runtime struct {
	plugins     []*Manifest
	commands    map[string]CommandDef
	hooks       map[string][]HookDef
	fileHooks   []hooks.Hook
	SmartSkills []SmartSkill
}

// NewRuntime creates a new plugin runtime.
func NewRuntime() *Runtime {
	return &Runtime{
		commands: make(map[string]CommandDef),
		hooks:    make(map[string][]HookDef),
	}
}

// LoadAll loads all installed plugins.
func (r *Runtime) LoadAll() error {
	return r.LoadForProject("")
}

// RuntimeComponents controls which installed contributions this runtime loads.
type RuntimeComponents struct {
	Commands bool
	Hooks    bool
	Skills   bool
}

// LoadForProject resolves all runtime contributions for a single session.
func (r *Runtime) LoadForProject(cwd string) error {
	return r.LoadComponents(cwd, RuntimeComponents{Commands: true, Hooks: true, Skills: true})
}

// LoadComponents replaces this runtime's active contributions on success.
func (r *Runtime) LoadComponents(cwd string, enabled RuntimeComponents) error {
	if !enabled.Commands && !enabled.Hooks {
		*r = *NewRuntime()
		if enabled.Skills {
			r.SmartSkills = AvailableSmartSkills(cwd)
		}
		return nil
	}
	packages, err := installedPackages(cwd)
	if err != nil {
		return err
	}
	var plugins []*Manifest
	var fileHooks []hooks.Hook
	for _, p := range packages {
		// Existing user slash commands and hooks historically load upon install.
		// Other scopes contribute executable hooks only after explicit activation.
		if p.state == StateDisabled || (p.scope != ScopeUser && p.state != StateActive) {
			continue
		}
		// Consent gate: capabilities changed since approval => this package
		// contributes no commands/hooks this session (fail closed).
		// User-scope installs and pre-consent activations baseline on
		// first observation after the consent store landed.
		if err := gatePackageConsent(context.Background(), p.dir, p.manifest, true); err != nil {
			fmt.Fprintf(os.Stderr, "WARNING: plugin %q withheld pending extension consent: %v\n", p.manifest.Name, err)
			continue
		}
		m := &Manifest{Name: p.manifest.Name, Version: p.manifest.Version}
		if enabled.Commands {
			m, err = LoadManifest(p.dir)
			if err != nil {
				return err
			}
			if !enabled.Hooks {
				m.Hooks = nil
			}
		} else {
			for _, h := range p.manifest.Hooks {
				m.Hooks = append(m.Hooks, HookDef{Event: h.Event, Command: h.Command, Priority: h.Priority, Async: h.Async})
			}
		}
		m.root = p.dir
		plugins = append(plugins, m)
		if enabled.Hooks && p.state == StateActive {
			owned, err := p.packagedHooks()
			if err != nil {
				return fmt.Errorf("plugin %q: %w", m.Name, err)
			}
			fileHooks = append(fileHooks, owned...)
		}
	}
	if err := r.rebuildIndexes(plugins); err != nil {
		return err
	}
	r.plugins = plugins
	r.fileHooks = fileHooks
	r.SmartSkills = nil
	if enabled.Skills {
		r.SmartSkills = AvailableSmartSkills(cwd)
	}
	return nil
}

func (p installedPackage) packagedHooks() ([]hooks.Hook, error) {
	components, err := DiscoverComponents(p.dir)
	if err != nil || len(components.HookFiles) == 0 {
		return nil, err
	}
	root, err := os.OpenRoot(p.dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var out []hooks.Hook
	for _, path := range components.HookFiles {
		if filepath.Ext(path) != ".md" {
			continue
		}
		rel, err := filepath.Rel(p.dir, path)
		if err != nil {
			return nil, err
		}
		data, err := root.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		hook, err := hooks.ParseCommandHook(path, data, p.dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		if hook != nil {
			hook.Name = fmt.Sprintf("plugin:%s:file:%s", p.manifest.Name, filepath.ToSlash(rel))
			out = append(out, *hook)
		}
	}
	return out, nil
}

func (r *Runtime) rebuildIndexes(plugins []*Manifest) error {
	// Rebuild derived indexes from the authoritative manifest set. Without
	// clearing these maps, a reload leaves commands and hooks from removed
	// plugins executable for the rest of the process lifetime.
	commands := make(map[string]CommandDef)
	hooks := make(map[string][]HookDef)
	for _, p := range plugins {
		for _, cmd := range p.Commands {
			if err := validateRuntimeCommandName(cmd.Name); err != nil {
				return fmt.Errorf("plugin %q: %w", p.Name, err)
			}
			if owner, exists := commands[cmd.Name]; exists {
				return fmt.Errorf("plugin command %q is declared more than once (already registered as %q)", cmd.Name, owner.Name)
			}
			cmd.root = p.root
			commands[cmd.Name] = cmd
		}
		for _, h := range p.Hooks {
			h.root, h.owner = p.root, p.Name
			hooks[h.Event] = append(hooks[h.Event], h)
		}
	}
	r.commands = commands
	r.hooks = hooks
	return nil
}

func validateRuntimeCommandName(name string) error {
	if name == "" {
		return fmt.Errorf("command name is required")
	}
	if strings.TrimSpace(name) != name || strings.HasPrefix(name, "/") || strings.ContainsAny(name, " \t\r\n") {
		return fmt.Errorf("invalid command name %q", name)
	}
	return nil
}

// ExecuteCommand runs a plugin command.
func (r *Runtime) ExecuteCommand(name string, args []string) (string, error) {
	cmd, ok := r.commands[name]
	if !ok {
		return "", fmt.Errorf("unknown plugin command: %s", name)
	}
	if cmd.Script == "" {
		return "", fmt.Errorf("command %s has no script", name)
	}
	ctx := context.Background()
	c := exec.CommandContext(ctx, "bash", "-c", cmd.Script, cmd.Name) // #nosec G204 -- cmd.Script comes from a locally installed plugin's own manifest, trusted like other plugin config
	c.Args = append(c.Args, args...)
	c.Dir = cmd.root
	c.Env = append(reflectenv.ExtensionEnv(), EnvPluginRoot+"="+cmd.root)
	out, err := procgroup.CombinedOutput(c)
	if err != nil {
		return string(out), fmt.Errorf("command failed: %w", err)
	}
	return string(out), nil
}

func pluginHookEnvKey(key string) string {
	var b strings.Builder
	b.WriteString("REFLECT_")
	for _, r := range strings.ToUpper(key) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == len("REFLECT_") {
		b.WriteString("DATA")
	}
	return b.String()
}

// LifecycleHooks returns owned hooks for registration on the session's registry.
func (r *Runtime) LifecycleHooks() []hooks.Hook {
	out := append([]hooks.Hook(nil), r.fileHooks...)
	for event, hookList := range r.hooks {
		for i, h := range hookList {
			priority := h.Priority
			if priority == 0 {
				priority = 100
			}
			handler := hooks.Hook{
				Name:     fmt.Sprintf("plugin:%s:%s:%d", h.owner, event, i),
				Event:    hooks.EventType(hooks.CanonicalEvent(event)),
				Priority: priority,
				Fn: func(ctx context.Context, data map[string]interface{}) error {
					ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
					defer cancel()
					c := exec.CommandContext(ctx, "bash", "-c", h.Command) // #nosec G204 -- executable hook belongs to a trusted installed plugin.
					c.Dir = h.root
					c.Env = pluginHookEnv(h.root, h.owner, nil)
					for k, v := range data {
						c.Env = append(c.Env, fmt.Sprintf("%s=%v", pluginHookEnvKey(k), v))
					}
					if out, err := procgroup.CombinedOutput(c); err != nil {
						return fmt.Errorf("plugin hook: %w\n%s", err, out)
					}
					return nil
				},
			}
			if h.Async {
				run := handler.Fn
				handler.Fn = func(ctx context.Context, data map[string]interface{}) error {
					payload := maps.Clone(data)
					hooks.RunAsync(ctx, func(ctx context.Context) { _ = run(ctx, payload) })
					return nil
				}
			}
			out = append(out, handler)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *Runtime) RegisterHooks() {
	for _, h := range r.LifecycleHooks() {
		hooks.Register(h)
	}
}

// CommandList returns all available plugin commands.
func (r *Runtime) CommandList() []CommandDef {
	var out []CommandDef
	for _, cmd := range r.commands {
		out = append(out, cmd)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// IsCommand checks if a name is a plugin command.
func (r *Runtime) IsCommand(name string) bool {
	_, ok := r.commands[name]
	return ok
}

// ListPlugins returns all loaded plugin manifests.
func (r *Runtime) ListPlugins() []*Manifest {
	return r.plugins
}
