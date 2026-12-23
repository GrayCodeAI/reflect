package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
	"github.com/GrayCodeAI/reflect/internal/tool"
)

func TestConfiguredStartupMCPServersLoadsPluginWithExplicitOverride(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	dir := filepath.Join(os.Getenv("REFLECT_STATE_DIR"), "plugins", "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := `{"name":"workspace","version":"0.1.0","components":{"mcp":[{"name":"graycode_resolve","command":"resolve","args":["mcp","serve","--repo","${project_root}"]},{"name":"graycode_recall","command":"recall","args":["mcp","serve","--scope","${project_name}"]}]}}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	original := mcpServers
	mcpServers = nil
	t.Cleanup(func() { mcpServers = original })
	settings := reflectconfig.Settings{MCPServers: []reflectconfig.MCPServerConfig{{Name: "graycode_resolve", Command: "custom-resolve"}}}
	servers := configuredStartupMCPServers(settings)
	if len(servers) != 2 || servers[0].command != "custom-resolve" || servers[1].command != "recall" {
		t.Fatalf("plugin contributions/override failed: %+v", servers)
	}
	for _, server := range servers {
		for _, arg := range server.args {
			if strings.Contains(arg, "${") {
				t.Fatal("unexpanded argument", arg)
			}
		}
	}
	summary := mcpConfigSummary(settings)
	if !strings.Contains(summary, "graycode_recall") || !strings.Contains(summary, "custom-resolve") {
		t.Fatalf("diagnostics omit effective plugin configuration: %s", summary)
	}
}

type registryTestTool struct {
	name string
}

func (t registryTestTool) Name() string { return t.name }

func (t registryTestTool) Description() string { return t.name }

func (t registryTestTool) Parameters() map[string]interface{} { return map[string]interface{}{} }

func (t registryTestTool) Execute(context.Context, json.RawMessage) (string, error) {
	return "", nil
}

func TestLoadStartupMCPToolSets_UsesTimeoutAndPreservesOrder(t *testing.T) {
	orig := defaultRegistryLoadMCPTools
	t.Cleanup(func() { defaultRegistryLoadMCPTools = orig })

	var mu sync.Mutex
	seenDeadlines := map[string]time.Time{}
	defaultRegistryLoadMCPTools = func(ctx context.Context, name, command string, _ tool.MCPToolOptions, args ...string) ([]tool.Tool, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatalf("expected deadline for %s", name)
		}
		mu.Lock()
		seenDeadlines[name] = deadline
		mu.Unlock()
		return []tool.Tool{registryTestTool{name: name}}, nil
	}

	sets := loadStartupMCPToolSets([]startupMCPServerSpec{
		{name: "alpha", command: "alpha-mcp"},
		{name: "beta", command: "beta-mcp"},
	})

	if len(sets) != 2 {
		t.Fatalf("expected 2 result slots, got %d", len(sets))
	}
	for i, want := range []string{"alpha", "beta"} {
		if len(sets[i]) != 1 {
			t.Fatalf("slot %d: expected 1 tool, got %d", i, len(sets[i]))
		}
		if got := sets[i][0].Name(); got != want {
			t.Fatalf("slot %d: got %q want %q", i, got, want)
		}
		mu.Lock()
		deadline, ok := seenDeadlines[want]
		mu.Unlock()
		if !ok {
			t.Fatalf("missing deadline for %s", want)
		}
		until := time.Until(deadline)
		if until <= 0 || until > startupMCPToolLoadTimeout {
			t.Fatalf("%s deadline = %s, want within (0,%s]", want, until, startupMCPToolLoadTimeout)
		}
	}
}

func TestConfiguredStartupMCPServers_DispatchesByType(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	settings := reflectconfig.Settings{
		MCPServers: []reflectconfig.MCPServerConfig{
			{Name: "stdio-default", Command: "stdio-mcp"},
			{Name: "stdio-explicit", Type: "stdio", Command: "stdio-mcp-2"},
			{Name: "http-server", Type: "http", URL: "https://example.com/mcp"},
			{Name: "sse-server", Type: "sse", URL: "https://example.com/sse", Headers: map[string]string{"X-Custom": "1"}},
			{Name: "ws-server", Type: "websocket", URL: "wss://example.com/ws"},
			// Invalid/incomplete entries must be skipped, not error.
			{Name: "", Command: "no-name"},
			{Name: "no-command"},                // stdio with no Command
			{Name: "http-no-url", Type: "http"}, // http with no URL
			{Name: "unknown-type", Type: "carrier-pigeon", URL: "x"},
		},
	}

	specs := configuredStartupMCPServers(settings)

	byName := make(map[string]startupMCPServerSpec, len(specs))
	for _, s := range specs {
		byName[s.name] = s
	}
	if len(specs) != 5 {
		t.Fatalf("expected 5 valid specs, got %d: %+v", len(specs), specs)
	}

	stdioDefault, ok := byName["stdio-default"]
	if !ok || stdioDefault.isRemote() || stdioDefault.command != "stdio-mcp" {
		t.Fatalf("stdio-default spec wrong: %+v (ok=%v)", stdioDefault, ok)
	}

	httpServer, ok := byName["http-server"]
	if !ok || !httpServer.isRemote() || httpServer.serverType != "http" || httpServer.url != "https://example.com/mcp" {
		t.Fatalf("http-server spec wrong: %+v (ok=%v)", httpServer, ok)
	}

	sseServer, ok := byName["sse-server"]
	if !ok || sseServer.serverType != "sse" || sseServer.headers["X-Custom"] != "1" {
		t.Fatalf("sse-server spec wrong: %+v (ok=%v)", sseServer, ok)
	}

	wsServer, ok := byName["ws-server"]
	if !ok || wsServer.serverType != "websocket" {
		t.Fatalf("ws-server spec wrong: %+v (ok=%v)", wsServer, ok)
	}

	for _, missing := range []string{"", "no-command", "http-no-url", "unknown-type"} {
		if _, found := byName[missing]; found {
			t.Fatalf("expected %q to be skipped, but it was included", missing)
		}
	}
}

func TestLoadStartupMCPToolSets_DispatchesRemoteSpecsToRemoteLoader(t *testing.T) {
	origStdio := defaultRegistryLoadMCPTools
	origRemote := defaultRegistryLoadRemoteMCPTools
	t.Cleanup(func() {
		defaultRegistryLoadMCPTools = origStdio
		defaultRegistryLoadRemoteMCPTools = origRemote
	})

	var stdioCalled, remoteCalled bool
	var gotServerType, gotURL string
	var gotHeaders map[string]string

	defaultRegistryLoadMCPTools = func(ctx context.Context, name, command string, _ tool.MCPToolOptions, args ...string) ([]tool.Tool, error) {
		stdioCalled = true
		return []tool.Tool{registryTestTool{name: name}}, nil
	}
	defaultRegistryLoadRemoteMCPTools = func(ctx context.Context, name, serverType, url string, headers map[string]string, _ tool.MCPToolOptions) ([]tool.Tool, error) {
		remoteCalled = true
		gotServerType = serverType
		gotURL = url
		gotHeaders = headers
		return []tool.Tool{registryTestTool{name: name}}, nil
	}

	sets := loadStartupMCPToolSets([]startupMCPServerSpec{
		{name: "stdio-one", command: "cmd"},
		{
			name:       "remote-one",
			serverType: "http",
			url:        "https://example.com/mcp",
			headers:    map[string]string{"Authorization": "Bearer xyz"},
		},
	})

	if !stdioCalled {
		t.Error("expected the stdio loader to be called for the stdio spec")
	}
	if !remoteCalled {
		t.Fatal("expected the remote loader to be called for the remote spec")
	}
	if gotServerType != "http" || gotURL != "https://example.com/mcp" {
		t.Errorf("remote loader got serverType=%q url=%q", gotServerType, gotURL)
	}
	if gotHeaders["Authorization"] != "Bearer xyz" {
		t.Errorf("remote loader did not receive configured headers: %+v", gotHeaders)
	}
	if len(sets) != 2 || len(sets[0]) != 1 || len(sets[1]) != 1 {
		t.Fatalf("expected both specs to produce one tool each, got %+v", sets)
	}
}

func TestMergedMCPHeaders_ConfiguredAuthorizationTakesPrecedence(t *testing.T) {
	cfg := reflectconfig.MCPServerConfig{
		Name:    "svc",
		Headers: map[string]string{"Authorization": "Bearer static-token", "X-Other": "1"},
	}
	headers := mergedMCPHeaders(cfg)
	if headers["Authorization"] != "Bearer static-token" {
		t.Errorf("expected static Authorization header to win, got %q", headers["Authorization"])
	}
	if headers["X-Other"] != "1" {
		t.Errorf("expected other static headers to be preserved, got %+v", headers)
	}
}

func TestNativeToolPluginSlotsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range nativeToolPlugins() {
		if seen[p.slotID()] {
			t.Fatalf("native tool slot registered twice: %s", p.slotID())
		}
		seen[p.slotID()] = true
	}
}

func TestDefaultRegistry_SkipsFailedStartupMCPServers(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	orig := defaultRegistryLoadMCPTools
	t.Cleanup(func() { defaultRegistryLoadMCPTools = orig })

	defaultRegistryLoadMCPTools = func(ctx context.Context, name, command string, _ tool.MCPToolOptions, args ...string) ([]tool.Tool, error) {
		return nil, errors.New("boom")
	}

	registry, err := defaultRegistry(reflectconfig.Settings{
		MCPServers: []reflectconfig.MCPServerConfig{{Name: "demo", Command: "demo-mcp"}},
	})
	if err != nil {
		t.Fatalf("defaultRegistry returned error: %v", err)
	}
	if _, ok := registry.Get("Bash"); !ok {
		t.Fatal("expected essential tools to remain available when MCP startup load fails")
	}
}

// An npx server needs seconds to start. It must arrive late instead of never,
// and must not hold back the servers that are ready.
func TestDefaultRegistry_SlowMCPServerArrivesLater(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	orig := defaultRegistryLoadMCPTools
	t.Cleanup(func() { defaultRegistryLoadMCPTools = orig })
	const startTime = 2500 * time.Millisecond
	defaultRegistryLoadMCPTools = func(ctx context.Context, name, command string, _ tool.MCPToolOptions, args ...string) ([]tool.Tool, error) {
		if name == "npx" {
			select {
			case <-time.After(startTime):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return []tool.Tool{registryTestTool{name: "mcp__" + name + "__tool"}}, nil
	}

	start := time.Now()
	registry, err := defaultRegistry(reflectconfig.Settings{
		MCPServers: []reflectconfig.MCPServerConfig{{Name: "ready", Command: "ready-mcp"}, {Name: "npx", Command: "npx"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	arrived := func(name string) time.Duration {
		for time.Since(start) < 15*time.Second {
			if _, ok := registry.Get("mcp__" + name + "__tool"); ok {
				return time.Since(start)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("the tools of the %q server never arrived", name)
		return 0
	}
	if at := arrived("ready"); at >= startTime {
		t.Errorf("the ready server's tools arrived after %s, with the slow server's", at)
	}
	arrived("npx")
}
