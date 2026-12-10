package cmd

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/harness/profile"
	"github.com/GrayCodeAI/reflect/internal/plugin"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

const startupMCPToolLoadTimeout = 1500 * time.Millisecond

var (
	defaultRegistryLoadMCPTools       = tool.LoadMCPTools
	defaultRegistryLoadRemoteMCPTools = tool.LoadRemoteMCPTools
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
}

func (s startupMCPServerSpec) isRemote() bool { return s.serverType != "" }

func configuredStartupMCPServers(settings reflectconfig.Settings) []startupMCPServerSpec {
	cwd, _ := os.Getwd()
	return startupMCPServersForWorkspace(settings, cwd)
}

func startupMCPServersForWorkspace(settings reflectconfig.Settings, cwd string) []startupMCPServerSpec {
	servers := make([]startupMCPServerSpec, 0, len(settings.MCPServers)+len(mcpServers))
	for _, cfg := range settings.MCPServers {
		if cfg.Name == "" {
			continue
		}
		switch cfg.Type {
		case "", "stdio":
			if cfg.Command == "" {
				continue
			}
			servers = append(servers, startupMCPServerSpec{
				name:    cfg.Name,
				command: cfg.Command,
				args:    cfg.Args,
			})
		case "http", "sse", "websocket":
			if cfg.URL == "" {
				continue
			}
			servers = append(servers, startupMCPServerSpec{
				name:       cfg.Name,
				serverType: cfg.Type,
				url:        cfg.URL,
				headers:    mergedMCPHeaders(cfg),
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

// mergedMCPHeaders combines a remote MCP server's static configured headers
// with an auto-injected "Authorization: Bearer <token>" if a valid,
// non-expired OAuth token is stored for this server (see
// internal/tool/mcp_auth.go). A configured static Authorization header, if
// any, takes precedence over the auto-injected one.
func mergedMCPHeaders(cfg reflectconfig.MCPServerConfig) map[string]string {
	headers := make(map[string]string, len(cfg.Headers)+1)
	for k, v := range cfg.Headers {
		headers[k] = v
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
func loadStartupMCPToolSetsWith(loadMCP func(context.Context, string, string, ...string) ([]tool.Tool, error), loadRemoteMCP func(context.Context, string, string, string, map[string]string) ([]tool.Tool, error), servers []startupMCPServerSpec) [][]tool.Tool {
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
				mcpTools, err = loadRemoteMCP(ctx, spec.name, spec.serverType, spec.url, spec.headers)
			} else {
				mcpTools, err = loadMCP(ctx, spec.name, spec.command, spec.args...)
			}
			if err != nil {
				return
			}
			results[i] = mcpTools
		}(i, spec)
	}
	wg.Wait()
	return results
}

// defaultRegistry is shared by chat, exec, print, daemon and ACP sessions.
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
		go func() {
			external, _ := filterAvailableTools(loadMCP(), false, nil, deny)
			for _, t := range external {
				_ = registry.Register(t)
			}
		}()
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
