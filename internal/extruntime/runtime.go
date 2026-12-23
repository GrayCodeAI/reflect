// Package extruntime implements Reflect's in-process extension runtime.
// Extensions are Go modules (like Pi's TypeScript extensions, but compiled
// into the host binary or loaded as subprocesses). Unlike the script-based
// internal/extensions package, this runtime runs inside the process and
// can:
//
//   - register custom tools into the tool.Registry
//   - register slash commands
//   - intercept tool calls (pre/post execute) via the tool.Pipeline
//   - receive session lifecycle events
//
// Extensions are declared in a manifest.json under
// ~/.reflect/extensions/<name>/ or ./.reflect/extensions/<name>/:
//
//	{
//	  "name": "my-ext",
//	  "description": "...",
//	  "version": "1.0.0",
//	  "tools": [{"name": "greet", "description": "...", "parameters": {...}}],
//	  "commands": [{"name": "hello", "description": "...", "script": "hello.sh"}],
//	  "hooks": {"pre": ["hooks/pre.sh"], "post": ["hooks/post.sh"]}
//	}
//
// The runtime loads manifests, builds a Runtime that can be wired into a
// tool.Registry and tool.Pipeline, and reports lifecycle events.
package extruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/storage"
	"github.com/GrayCodeAI/reflect/internal/tool"
	"github.com/GrayCodeAI/reflect/internal/trust"
)

// ToolDef describes a tool an extension contributes. The handler is a
// subprocess script invoked with the JSON input on stdin.
type ToolDef struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Script      string                 `json:"script"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
	Required    []string               `json:"required,omitempty"`
}

// CommandDef describes a slash command an extension contributes.
type CommandDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Script      string `json:"script"`
}

// Manifest is an extension's declaration.
type Manifest struct {
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Version     string       `json:"version,omitempty"`
	Tools       []ToolDef    `json:"tools,omitempty"`
	Commands    []CommandDef `json:"commands,omitempty"`
	PreHooks    []string     `json:"pre_hooks,omitempty"`
	PostHooks   []string     `json:"post_hooks,omitempty"`
	// LifecycleHooks are scripts invoked by Notify with the event name as
	// argv[1] ("session_start", "session_end", "prompt", ...).
	LifecycleHooks []string `json:"lifecycle_hooks,omitempty"`
	Dir            string   `json:"-"` // absolute extension directory
}

// Dir returns the user extensions directory.
func Dir() string { return filepath.Join(storage.ConfigDir(), "extensions") }

// ProjectDir returns the project-local extensions directory.
func ProjectDir(cwd string) string {
	return filepath.Join(cwd, ".reflect", "extensions")
}

// LoadAll loads global extensions and, only when the workspace is trusted
// (trust.AllowLoadPath passes), project extensions. Global extensions are
// always loaded: they live under the user's own config dir. Project
// extensions come from a potentially untrusted checkout, so they are
// gated. Errors loading either root abort the load — the caller decides
// whether a broken extension set blocks startup.
func LoadAll(cwd string) ([]Manifest, error) {
	loaded, err := loadFrom(Dir())
	if err != nil {
		return nil, err
	}
	out := loaded
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	if cwd != "" {
		// Gate on the extensions root itself: AllowLoadPath checks for
		// project automation markers inside the path, so the workspace
		// root (no markers) would always pass.
		if err := trust.AllowLoadPath(ProjectDir(cwd)); err == nil {
			project, err := loadFrom(ProjectDir(cwd))
			if err != nil {
				return nil, err
			}
			out = append(out, project...)
		}
	}
	return out, nil
}

func loadFrom(root string) ([]Manifest, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Manifest
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, e.Name(), "manifest.json"))
		if err != nil {
			continue
		}
		var m Manifest
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		if m.Name == "" {
			m.Name = e.Name()
		}
		m.Dir = filepath.Join(root, e.Name())
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Runtime holds loaded extensions and applies them to a host.
type Runtime struct {
	mu        sync.RWMutex
	manifests []Manifest
}

// New creates an empty runtime.
func New() *Runtime { return &Runtime{} }

// LoadAll loads global and project extensions into the runtime.
func (r *Runtime) LoadAll(cwd string) error {
	loaded, err := LoadAll(cwd)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.manifests = loaded
	r.mu.Unlock()
	return nil
}

// Manifests returns the loaded manifests.
func (r *Runtime) Manifests() []Manifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Manifest, len(r.manifests))
	copy(out, r.manifests)
	return out
}

// Notify fires a lifecycle event (e.g. "session_start", "session_end",
// "prompt") to every manifest's lifecycle hooks. Hooks run best-effort:
// a failing or non-zero hook never blocks the host. Events pass through
// as the script's single argument.
func (r *Runtime) Notify(ctx context.Context, event string) {
	r.mu.RLock()
	manifests := make([]Manifest, len(r.manifests))
	copy(manifests, r.manifests)
	r.mu.RUnlock()
	for _, m := range manifests {
		for _, hook := range m.LifecycleHooks {
			_, _ = runScript(ctx, m.Dir, hook, []string{event})
		}
	}
}

// ExecuteCommand runs an extension command script.
func (r *Runtime) ExecuteCommand(ctx context.Context, name string, args []string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, m := range r.manifests {
		for _, c := range m.Commands {
			if c.Name == name {
				return runScript(ctx, m.Dir, c.Script, args)
			}
		}
	}
	return "", fmt.Errorf("unknown extension command %q", name)
}

// ToolList returns the extension tools as tool.Tool values for candidate
// registration. Manifests are re-read on each call, so the result always
// reflects the current extension set.
func (r *Runtime) ToolList() []tool.Tool {
	r.mu.RLock()
	manifests := make([]Manifest, len(r.manifests))
	copy(manifests, r.manifests)
	r.mu.RUnlock()
	var out []tool.Tool
	for _, m := range manifests {
		for _, td := range m.Tools {
			out = append(out, NewScriptTool(m.Dir, td))
		}
	}
	return out
}

// RegisterTools registers every extension tool into reg. Duplicate names
// (including collisions with built-in tools) are skipped, not fatal.
func (r *Runtime) RegisterTools(reg *tool.Registry) error {
	for _, t := range r.ToolList() {
		if err := reg.Register(t); err != nil {
			continue // collision: built-in or earlier extension wins
		}
	}
	return nil
}

// RegisterInterceptors wires pre/post hook scripts into the pipeline.
// Pre hooks run before execution; a non-zero exit short-circuits with the
// script's output as the denial reason. Post hooks run after execution and
// may rewrite the result output via the `output` field of their JSON stdout.
// Returns a disposer that removes all registered interceptors.
func (r *Runtime) RegisterInterceptors(p *tool.Pipeline) func() {
	r.mu.RLock()
	manifests := make([]Manifest, len(r.manifests))
	copy(manifests, r.manifests)
	r.mu.RUnlock()
	var disposers []func()
	for _, m := range manifests {
		for _, hook := range m.PreHooks {
			disposers = append(disposers, p.Register(tool.StagePreExecute, preHookInterceptor(m.Dir, hook)))
		}
		for _, hook := range m.PostHooks {
			disposers = append(disposers, p.Register(tool.StagePostExecute, postHookInterceptor(m.Dir, hook)))
		}
	}
	return func() {
		for i := len(disposers) - 1; i >= 0; i-- {
			disposers[i]()
		}
	}
}

func runScript(ctx context.Context, dir, script string, args []string) (string, error) {
	path := filepath.Join(dir, script)
	if !strings.HasPrefix(path, filepath.Clean(dir)+string(os.PathSeparator)) {
		return "", errors.New("extension script escapes extension directory")
	}
	c := exec.CommandContext(ctx, "sh", append([]string{path}, args...)...) // #nosec G204 -- path is confined to the extension dir
	c.Env = env.ExtensionEnv()
	// A program the script leaves running keeps the output pipe open. Do not
	// wait for it: the script itself is done.
	c.WaitDelay = time.Second
	out, err := c.CombinedOutput()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return string(out), fmt.Errorf("extension script %s failed: %w: %s", script, err, string(out))
	}
	return string(out), nil
}

// preHookInterceptor denies the call when the hook exits non-zero.
func preHookInterceptor(dir, hook string) tool.InterceptFn {
	return func(ctx context.Context, req tool.ToolRequest, _ *tool.ToolResult, next func() error) error {
		out, err := runScript(ctx, dir, hook, []string{"pre", req.Call.Name})
		if err != nil {
			return tool.ShortCircuitDeny(strings.TrimSpace(out))
		}
		return next()
	}
}

// postHookInterceptor may rewrite res.Output from the hook's JSON stdout.
func postHookInterceptor(dir, hook string) tool.InterceptFn {
	return func(ctx context.Context, req tool.ToolRequest, res *tool.ToolResult, next func() error) error {
		if err := next(); err != nil {
			return err
		}
		if res == nil || res.Output == "" {
			return nil
		}
		out, err := runScript(ctx, dir, hook, []string{"post", req.Call.Name})
		if err != nil {
			return nil // post hooks are advisory; never break the result
		}
		var parsed struct {
			Output string `json:"output"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(out)), &parsed) == nil && parsed.Output != "" {
			res.Output = parsed.Output
		}
		return nil
	}
}

// ScriptTool adapts an extension ToolDef to tool.Tool by running its script
// with the JSON input on stdin.
type ScriptTool struct {
	dir string
	def ToolDef
}

// NewScriptTool builds a ScriptTool.
func NewScriptTool(dir string, def ToolDef) ScriptTool {
	return ScriptTool{dir: dir, def: def}
}

func (t ScriptTool) Name() string        { return t.def.Name }
func (t ScriptTool) Description() string { return t.def.Description }
func (t ScriptTool) Parameters() map[string]interface{} {
	if t.def.Parameters == nil {
		return map[string]interface{}{"type": "object"}
	}
	return t.def.Parameters
}

func (t ScriptTool) Schema() tool.ToolSchema {
	return tool.ToolSchema{
		Type:       "object",
		Properties: schemaPropertiesFrom(t.def.Parameters),
		Required:   t.def.Required,
	}
}

func schemaPropertiesFrom(params map[string]interface{}) map[string]tool.SchemaProperty {
	props := make(map[string]tool.SchemaProperty)
	for name, raw := range params {
		if m, ok := raw.(map[string]interface{}); ok {
			prop := tool.SchemaProperty{Type: stringValue(m, "type")}
			if d, ok := m["description"].(string); ok {
				prop.Description = d
			}
			props[name] = prop
		}
	}
	return props
}

func stringValue(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func (t ScriptTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	c := exec.CommandContext(ctx, "sh", filepath.Join(t.dir, t.def.Script)) // #nosec G204 -- script path from trusted local manifest
	c.Env = env.ExtensionEnv()
	c.Stdin = strings.NewReader(string(input))
	c.WaitDelay = time.Second // as in runScript
	out, err := c.CombinedOutput()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("extension tool %s failed: %w: %s", t.def.Name, err, string(out))
	}
	return strings.TrimSpace(string(out)), nil
}
