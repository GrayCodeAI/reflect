package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	reflectenv "github.com/GrayCodeAI/reflect/internal/env"
	"github.com/GrayCodeAI/reflect/internal/extensionconsent"
	"github.com/GrayCodeAI/reflect/internal/extruntime"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

// startupMCPToolLoadTimeout leaves an npx or uvx server time to download and
// start. Sessions do not wait for it: servers load in the background.
const startupMCPToolLoadTimeout = 30 * time.Second

type (
	mcpStdioLoader  func(ctx context.Context, name, command string, opts tool.MCPToolOptions, args ...string) ([]tool.Tool, error)
	mcpRemoteLoader func(ctx context.Context, name, serverType, url string, headers map[string]string, opts tool.MCPToolOptions) ([]tool.Tool, error)
)

var (
	defaultRegistryLoadMCPTools       mcpStdioLoader  = tool.LoadMCPToolsWithOptions
	defaultRegistryLoadRemoteMCPTools mcpRemoteLoader = tool.LoadRemoteMCPToolsWithOptions
)

type startupMCPServerSpec struct {
	name    string
	command string
	args    []string

	// Set only for non-stdio (remote) servers: serverType is "http", "sse",
	// or "websocket", url is the server's endpoint, and headers carries any
	// static headers from config plus an auto-injected OAuth bearer token
	// if one is stored for this server (see internal/mcp/oauth.go).
	serverType string
	url        string
	headers    map[string]string

	// Per-server hardening from settings config (trusted sources only):
	// explicit subprocess env (stdio), tool include/exclude, call timeout,
	// approval-category override.
	env              map[string]string
	includeTools     []string
	excludeTools     []string
	timeoutSeconds   int
	approvalCategory string
}

func (s startupMCPServerSpec) isRemote() bool { return s.serverType != "" }

func (s startupMCPServerSpec) options() tool.MCPToolOptions {
	opts := tool.MCPToolOptions{
		IncludeTools:     s.includeTools,
		ExcludeTools:     s.excludeTools,
		ApprovalCategory: s.approvalCategory,
	}
	if s.timeoutSeconds > 0 {
		opts.Timeout = time.Duration(s.timeoutSeconds) * time.Second
	}
	if !s.isRemote() && len(s.env) > 0 {
		opts.Env = s.env
	}
	return opts
}

// configuredStartupMCPServers lists configured servers without side
// effects (display/status paths must neither baseline consent nor hide
// servers). The load path uses startupMCPServersForWorkspace, which gates.
func configuredStartupMCPServers(settings reflectconfig.Settings) []startupMCPServerSpec {
	cwd, _ := os.Getwd()
	return collectStartupMCPServers(settings, cwd, false)
}

// startupMCPServersForWorkspace is the load path: settings servers are
// consent-gated before they can connect.
func startupMCPServersForWorkspace(settings reflectconfig.Settings, cwd string) []startupMCPServerSpec {
	return collectStartupMCPServers(settings, cwd, true)
}

func collectStartupMCPServers(settings reflectconfig.Settings, cwd string, gated bool) []startupMCPServerSpec {
	servers := make([]startupMCPServerSpec, 0, len(settings.MCPServers)+len(mcpServers))
	for _, cfg := range settings.MCPServers {
		if cfg.Name == "" {
			continue
		}
		// Extension consent for settings-declared servers. Settings MCP
		// servers come from trusted user/global config (project settings
		// strip them), so a first-seen server baselines; a changed
		// command/env/filter set is withheld until consent is renewed
		// (REFLECT_EXTENSION_CONSENT=allow-new).
		if gated {
			if err := extensionconsent.Open("").Ensure(context.Background(), "mcp:"+cfg.Name, mcpServerCapabilities(cfg), extensionconsent.Policy{BaselineNew: true}); err != nil {
				slog.Warn("MCP server withheld pending extension consent", "server", cfg.Name, "error", err)
				continue
			}
		}
		switch cfg.Type {
		case "", "stdio":
			if cfg.Command == "" {
				continue
			}
			servers = append(servers, startupMCPServerSpec{
				name:             cfg.Name,
				command:          cfg.Command,
				args:             cfg.Args,
				env:              expandedMCPEnv(cfg.Env),
				includeTools:     cfg.IncludeTools,
				excludeTools:     cfg.ExcludeTools,
				timeoutSeconds:   cfg.TimeoutSeconds,
				approvalCategory: cfg.ApprovalCategory,
			})
		case "http", "sse", "websocket":
			if cfg.URL == "" {
				continue
			}
			servers = append(servers, startupMCPServerSpec{
				name:             cfg.Name,
				serverType:       cfg.Type,
				url:              cfg.URL,
				headers:          mergedMCPHeaders(cfg),
				includeTools:     cfg.IncludeTools,
				excludeTools:     cfg.ExcludeTools,
				timeoutSeconds:   cfg.TimeoutSeconds,
				approvalCategory: cfg.ApprovalCategory,
			})
		default:
			continue
		}
	}
	for _, cmd := range mcpServers {
		parts := strings.Fields(cmd)
		if len(parts) == 0 {
			continue
		}
		servers = append(servers, startupMCPServerSpec{
			name:    parts[0],
			command: parts[0],
			args:    parts[1:],
		})
	}
	// Explicit settings/CLI entries win over plugin server names. The plugin
	// discovery path already enforces managed/user/project scope and trust.
	seen := make(map[string]bool, len(servers))
	for _, server := range servers {
		seen[server.name] = true
	}
	if cwd != "" {
		for _, spec := range plugin.InstalledMCPServers(cwd) {
			if spec.Name == "" || seen[spec.Name] {
				continue
			}
			server := startupMCPServerSpec{name: spec.Name, command: spec.Command, args: spec.Args}
			if spec.URL != "" {
				server.serverType, server.url = "http", spec.URL
			} else if spec.Command == "" {
				continue
			}
			servers = append(servers, server)
			seen[spec.Name] = true
		}
	}
	return servers
}

// expandedMCPEnv expands {env:VAR} references in settings env values.
// Settings are a trusted source (project settings strip MCP servers), so
// expansion is permitted here — and only here.
func expandedMCPEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = reflectenv.ExpandTrustedEnvRefs(v, true)
	}
	return out
}

// mcpServerCapabilities is the consent capability set of a settings MCP
// server. Env/header values are hashed only (never persisted in clear);
// header values contribute just key names.
func mcpServerCapabilities(cfg reflectconfig.MCPServerConfig) []string {
	caps := []string{fmt.Sprintf("mcp:type=%s|command=%s|args=%s|url=%s|timeout=%d|approval=%s|include=%s|exclude=%s",
		cfg.Type, cfg.Command, strings.Join(cfg.Args, " "), cfg.URL, cfg.TimeoutSeconds, cfg.ApprovalCategory,
		strings.Join(cfg.IncludeTools, ","), strings.Join(cfg.ExcludeTools, ","))}
	envKeys := make([]string, 0, len(cfg.Env))
	for k := range cfg.Env {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	for _, k := range envKeys {
		caps = append(caps, "env:"+k+"="+cfg.Env[k])
	}
	headerKeys := make([]string, 0, len(cfg.Headers))
	for k := range cfg.Headers {
		headerKeys = append(headerKeys, k)
	}
	sort.Strings(headerKeys)
	caps = append(caps, "headers:"+strings.Join(headerKeys, ","))
	return caps
}

// mergedMCPHeaders combines a remote MCP server's static configured headers
// with an auto-injected "Authorization: Bearer <token>" if a valid,
// non-expired OAuth token is stored for this server (see
// internal/tool/mcp_auth.go). A configured static Authorization header, if
// any, takes precedence over the auto-injected one. Header values from
// trusted settings get {env:VAR} expansion.
func mergedMCPHeaders(cfg reflectconfig.MCPServerConfig) map[string]string {
	headers := make(map[string]string, len(cfg.Headers)+1)
	for k, v := range cfg.Headers {
		headers[k] = reflectenv.ExpandTrustedEnvRefs(v, true)
	}
	if _, hasAuth := headers["Authorization"]; !hasAuth {
		if bearer, ok := tool.AuthHeaderForMCPServer(cfg.Name); ok {
			headers["Authorization"] = bearer
		}
	}
	return headers
}

func loadStartupMCPToolSets(servers []startupMCPServerSpec) [][]tool.Tool {
	return loadStartupMCPToolSetsWith(defaultRegistryLoadMCPTools, defaultRegistryLoadRemoteMCPTools, servers)
}

// loadStartupMCPToolSetsWith loads MCP tool sets for the given servers using
// explicit loader functions (injected so callers can capture them by value and
// avoid racing tests that swap the package-level loader vars).
func loadStartupMCPToolSetsWith(loadMCP mcpStdioLoader, loadRemoteMCP mcpRemoteLoader, servers []startupMCPServerSpec) [][]tool.Tool {
	results := make([][]tool.Tool, len(servers))
	var wg sync.WaitGroup
	wg.Add(len(servers))
	for i, spec := range servers {
		go func(i int, spec startupMCPServerSpec) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), startupMCPToolLoadTimeout)
			defer cancel()

			var (
				mcpTools []tool.Tool
				err      error
			)
			if spec.isRemote() {
				mcpTools, err = loadRemoteMCP(ctx, spec.name, spec.serverType, spec.url, spec.headers, spec.options())
			} else {
				mcpTools, err = loadMCP(ctx, spec.name, spec.command, spec.options(), spec.args...)
			}
			if err != nil {
				slog.Warn("MCP server did not load, its tools are missing", "server", spec.name, "error", err)
				return
			}
			results[i] = mcpTools
		}(i, spec)
	}
	wg.Wait()
	return results
}

// defaultRegistry builds a fresh per-session registry (chat, exec,
// print, daemon and ACP sessions each get their own). Process-backed
// resources underneath — MCP connections (internal/tool) and LSP
// managers (internal/lsp) — are shared process-wide, so per-request
// registry construction no longer spawns a child process or a reaper
// goroutine per request.
func defaultRegistry(settings reflectconfig.Settings) (*tool.Registry, error) {
	plan, err := activeHarnessPlan()
	if err != nil {
		return nil, err
	}
	return registryForPlan(plan, settings)
}

func registryForPlan(plan profile.Plan, settings reflectconfig.Settings) (*tool.Registry, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return registryForWorkspace(plan, settings, cwd)
}

func registryForWorkspace(plan profile.Plan, settings reflectconfig.Settings, cwd string) (*tool.Registry, error) {
	if plan.Choice("tools") != "tools.standard" {
		selected, err := replacementTools(context.Background(), plan, cwd)
		if err != nil {
			return nil, err
		}
		return tool.NewRegistry(selected...), nil
	}
	plugins := nativeToolPlugins()
	candidates := make([]tool.Tool, 0, len(plugins))
	native := make(map[string]nativeToolPlugin)
	reserved := make(map[string]bool)
	runCode := tool.RunCodeTool{}
	reserveToolNames(reserved, runCode)
	if plan.Choice("program") == "program.wasm" {
		runCode, err := programTool(plan.Config("program"))
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, runCode)
		native[runCode.Name()] = nativeToolPlugin{tool: runCode, eager: true}
	}
	for _, p := range plugins {
		reserveToolNames(reserved, p.tool)
		if !p.enabled(plan) || (p.localPTY && !tool.LocalPTYAllowedForSetting(settings.Sandbox, settings.SandboxPreset)) {
			continue
		}
		candidates = append(candidates, p.tool)
		native[p.tool.Name()] = p
	}
	// A disabled native tool still owns its wire names. An external tool
	// cannot inherit its alias or its privileged permission policy.
	if plan.Enabled("tools.host") {
		candidates = appendExternalTools(candidates, reserved, tool.LoadHostTools())
	}
	if plan.Enabled("tools.installed") {
		installed, err := installedHarnessTools(cwd)
		if err != nil {
			return nil, err
		}
		candidates = appendExternalTools(candidates, reserved, installed)
	}
	// In-process extensions: global extensions always load; project
	// extensions only when trusted (gated inside extruntime.LoadAll).
	// Failures are non-fatal — a broken extension must not block startup.
	if extRuntime := extruntime.New(); extRuntime.LoadAll(cwd) == nil {
		candidates = appendExternalTools(candidates, reserved, extRuntime.ToolList())
	}

	// Capture the requested filter and MCP loaders before spawning any
	// background work. Explicitly requested remote names require discovery
	// before validating the allowlist. Normal startup discovers them lazily.
	allow, deny := parseToolListFromCLI(toolsFlag), parseToolListFromCLI(disallowedToolsFlag)
	explicit := toolsFlagSet
	discoverMCP := plan.Enabled("tools.mcp")
	loadStdio, loadRemote := defaultRegistryLoadMCPTools, defaultRegistryLoadRemoteMCPTools
	var servers []startupMCPServerSpec
	if discoverMCP && (!explicit || len(allow) > 0) {
		servers = startupMCPServersForWorkspace(settings, cwd)
	}
	loadMCP := func() []tool.Tool {
		var found []tool.Tool
		for _, set := range loadStartupMCPToolSetsWith(loadStdio, loadRemote, servers) {
			found = appendExternalTools(found, reserved, set)
		}
		return found
	}
	loadAsync := len(servers) > 0
	if explicit && loadAsync {
		// Only await servers if an explicit name is otherwise unresolved.
		for _, spec := range allow {
			if !strings.EqualFold(spec, "default") && findToolBySpec(candidates, spec) == nil {
				candidates = append(candidates, loadMCP()...)
				loadAsync = false
				break
			}
		}
	}

	selected, err := filterAvailableTools(candidates, explicit, allow, deny)
	if err != nil {
		return nil, err
	}
	var visible []string
	for i, t := range selected {
		p := native[t.Name()]
		if _, ok := t.(tool.BashTool); ok {
			bash, err := profileShell(plan)
			if err != nil {
				return nil, err
			}
			selected[i] = bash
		}
		if p.start != nil {
			selected[i] = p.start(cwd)
		}
		// An explicit --tools entry must be callable even when ToolSearch is
		// absent. A default bundle keeps the normal lazy model surface.
		if p.eager || explicitlySelectedTool(t, allow) {
			visible = append(visible, t.Name())
		}
	}
	registry := tool.NewRegistry(selected...)
	registry.EnableLazyModelSurface(visible)
	if loadAsync && (!explicit || containsDefaultTools(allow)) {
		// Each server joins when it is ready, so a slow one holds back no other.
		var mu sync.Mutex // guards reserved
		for _, spec := range servers {
			go func() {
				set := loadStartupMCPToolSetsWith(loadStdio, loadRemote, []startupMCPServerSpec{spec})[0]
				mu.Lock()
				defer mu.Unlock()
				external, _ := filterAvailableTools(appendExternalTools(nil, reserved, set), false, nil, deny)
				for _, t := range external {
					_ = registry.Register(t)
				}
			}()
		}
	}
	return registry, nil
}

func explicitlySelectedTool(t tool.Tool, specs []string) bool {
	for _, spec := range specs {
		if toolNameMatches(t, toolSpecName(spec)) {
			return true
		}
	}
	return false
}

func containsDefaultTools(specs []string) bool {
	for _, spec := range specs {
		if strings.EqualFold(spec, "default") {
			return true
		}
	}
	return false
}

func toolWireNames(t tool.Tool) []string {
	names := []string{t.Name()}
	if aliased, ok := t.(tool.AliasedTool); ok {
		names = append(names, aliased.Aliases()...)
	}
	return names
}

func reserveToolNames(reserved map[string]bool, t tool.Tool) {
	for _, name := range toolWireNames(t) {
		reserved[strings.ToLower(name)] = true
	}
}

func appendExternalTools(current []tool.Tool, reserved map[string]bool, incoming []tool.Tool) []tool.Tool {
	for _, t := range incoming {
		collision := false
		for _, name := range toolWireNames(t) {
			if reserved[strings.ToLower(name)] {
				collision = true
				break
			}
		}
		if !collision {
			reserveToolNames(reserved, t)
			current = append(current, t)
		}
	}
	return current
}
