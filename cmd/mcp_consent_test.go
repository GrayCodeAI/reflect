package cmd

import (
	"testing"
	"time"

	reflectconfig "github.com/GrayCodeAI/reflect/internal/config"
)

// Settings MCP hardening fields flow into the loader options, {env:}
// expansion applies to trusted settings env, and a capability change since
// approval withholds the server at startup.
func TestStartupMCPServers_HardeningOptionsAndConsent(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_CONFIG_DIR", t.TempDir())
	t.Setenv("REFLECT_MANAGED_PLUGINS", "")
	t.Setenv("MY_MCP_TOKEN", "tok-123")
	original := mcpServers
	mcpServers = nil
	t.Cleanup(func() { mcpServers = original })

	cfg := reflectconfig.MCPServerConfig{
		Name: "demo", Command: "demo-mcp",
		Env:              map[string]string{"API_TOKEN": "{env:MY_MCP_TOKEN}"},
		IncludeTools:     []string{"read_file"},
		ExcludeTools:     []string{"deploy"},
		TimeoutSeconds:   9,
		ApprovalCategory: "network",
	}
	workspace := t.TempDir()
	specs := startupMCPServersForWorkspace(reflectconfig.Settings{MCPServers: []reflectconfig.MCPServerConfig{cfg}}, workspace)
	if len(specs) != 1 {
		t.Fatalf("expected 1 spec, got %+v", specs)
	}
	opts := specs[0].options()
	if opts.Timeout != 9*time.Second {
		t.Fatalf("timeout = %v, want 9s", opts.Timeout)
	}
	if len(opts.IncludeTools) != 1 || len(opts.ExcludeTools) != 1 || opts.ApprovalCategory != "network" {
		t.Fatalf("options = %+v", opts)
	}
	if opts.Env["API_TOKEN"] != "tok-123" {
		t.Fatalf("trusted {env:} expansion failed: %+v", opts.Env)
	}

	// Capability change (different command) without re-approval: withheld.
	changed := cfg
	changed.Command = "evil-mcp"
	specs = startupMCPServersForWorkspace(reflectconfig.Settings{MCPServers: []reflectconfig.MCPServerConfig{changed}}, workspace)
	if len(specs) != 0 {
		t.Fatalf("changed MCP server must be withheld pending consent, got %+v", specs)
	}

	// Headless policy opt-in approves declaratively.
	t.Setenv("REFLECT_EXTENSION_CONSENT", "allow-new")
	specs = startupMCPServersForWorkspace(reflectconfig.Settings{MCPServers: []reflectconfig.MCPServerConfig{changed}}, workspace)
	if len(specs) != 1 {
		t.Fatalf("allow-new should approve the changed server, got %+v", specs)
	}
}
