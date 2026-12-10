package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/GrayCodeAI/reflect/internal/mcp"
)

// mcpClient is the minimal surface MCPTool needs from a connected MCP
// server, regardless of transport. CallTool and Close already have
// identical signatures across mcp.Server (stdio), mcp.HTTPServer, and
// mcp.WSServer — this interface lets MCPTool wrap any of them without
// changing any of those concrete types. ListTools deliberately isn't part
// of this interface: its signature differs per transport (stdio takes no
// ctx), so loaders capture it in a per-entry closure (mcpServerEntry)
// bound to the concrete type and call it on the registered winner.
type mcpClient interface {
	CallTool(ctx context.Context, name string, args map[string]interface{}) (string, error)
	Close() error
}

// mcpServerEntry is one process-wide shared MCP connection. Servers are
// shared because per-session registries (the daemon builds a fresh
// session per request) would otherwise spawn a new stdio child process
// plus reader goroutine on every request and overwrite the registry
// entry without closing the superseded server — leaking one child per
// request. Sharing lives here, at the connection layer, so registries
// stay independent.
//
// Identity (see stdioMCPIdentity/remoteMCPIdentity) decides reuse:
//   - same identity + live: keep the existing server, close the newly
//     spawned duplicate, bind the new tools to the existing server.
//     In-flight sessions keep working, and the common repeated-request
//     case spawns nothing (pre-connect fast path in the loaders).
//   - different identity under the same name: close the superseded
//     server and replace it (newest wins, the previous overwrite
//     semantics minus the leak). The name-keyed registry can only hold
//     one server per name; keeping the old one would bind the new
//     session to the wrong command/URL. In-flight tools bound to the
//     superseded server will fail after a replace — a same-name
//     redefinition is a config change, and alternating configs thrash
//     connect/close instead of leaking.
//   - same identity but dead: replace (see mcpServerAlive).
//
// The key may contain env/header values; it is held in memory only and
// never logged (the concrete servers retain the same values anyway).
type mcpServerEntry struct {
	key       string
	client    mcpClient
	listTools func(ctx context.Context) ([]mcp.Tool, error)
}

var connectedMCPServers = struct {
	sync.RWMutex
	servers map[string]mcpServerEntry
}{servers: make(map[string]mcpServerEntry)}

// mcpServerAlive reports whether a registered client can still serve
// calls. Transports that can detect a dead connection implement
// Alive() bool (*mcp.Server, *mcp.WSServer); the rest (stateless HTTP,
// test fakes) are assumed live.
func mcpServerAlive(client mcpClient) bool {
	if a, ok := client.(interface{ Alive() bool }); ok {
		return a.Alive()
	}
	return true
}

// canonicalMCPMap renders a string map in a stable order for identity
// keys (env entries for stdio, headers for remote transports).
func canonicalMCPMap(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, "\x00")
}

// stdioMCPIdentity is the reuse identity of a stdio server: name,
// command, args, and env (env changes the child's behavior). Timeout
// and include/exclude are deliberately excluded — they are per-tool
// wrapper state applied on every load, so they stay correct when a
// connection is reused.
func stdioMCPIdentity(name, command string, opts MCPToolOptions, args []string) string {
	return strings.Join([]string{"stdio", name, command, strings.Join(args, "\x00"), canonicalMCPMap(opts.Env)}, "\x00")
}

// remoteMCPIdentity is the reuse identity of a remote server: name,
// normalized transport type, URL, and headers (different credentials
// are a different server).
func remoteMCPIdentity(name, serverType, url string, headers map[string]string) string {
	return strings.Join([]string{serverType, name, url, canonicalMCPMap(headers)}, "\x00")
}

// lookupMCPServer returns the registered entry for name only when its
// identity matches key and it is still alive.
func lookupMCPServer(name, key string) (mcpServerEntry, bool) {
	connectedMCPServers.RLock()
	defer connectedMCPServers.RUnlock()
	entry, ok := connectedMCPServers.servers[name]
	if !ok || entry.key != key || !mcpServerAlive(entry.client) {
		return mcpServerEntry{}, false
	}
	return entry, true
}

// registerMCPServer records client under name/key and returns the
// winning entry plus the superseded client the caller must Close after
// this returns (closing under the lock could block other loads for up
// to the child's exit timeout):
//
//   - existing entry with the same key that is alive: winner is the
//     existing entry, superseded is the new client (close the duplicate).
//   - otherwise (no entry, different key, or existing entry is dead):
//     winner is the new entry, superseded is the previous client if any
//     (close the old server).
func registerMCPServer(name, key string, client mcpClient, listTools func(ctx context.Context) ([]mcp.Tool, error)) (mcpServerEntry, mcpClient) {
	connectedMCPServers.Lock()
	defer connectedMCPServers.Unlock()
	if existing, ok := connectedMCPServers.servers[name]; ok && existing.key == key && mcpServerAlive(existing.client) {
		return existing, client
	}
	entry := mcpServerEntry{key: key, client: client, listTools: listTools}
	var superseded mcpClient
	if existing, ok := connectedMCPServers.servers[name]; ok {
		superseded = existing.client
	}
	connectedMCPServers.servers[name] = entry
	return entry, superseded
}

// evictMCPServer removes name's entry when it still points at client
// (a concurrent replace may already have installed a newer server).
func evictMCPServer(name string, client mcpClient) {
	connectedMCPServers.Lock()
	defer connectedMCPServers.Unlock()
	if entry, ok := connectedMCPServers.servers[name]; ok && entry.client == client {
		delete(connectedMCPServers.servers, name)
	}
}

// mcpCloseAllTimeout bounds CloseAllMCPServers: concrete stdio closes are
// internally bounded (~5s then kill), but a remote transport close can
// block on a dead peer, and daemon shutdown must not hang on one.
const mcpCloseAllTimeout = 15 * time.Second

// CloseAllMCPServers closes every process-wide shared MCP connection and
// clears the registry, so a long-lived host (the daemon) can release
// stdio children and transports on shutdown instead of leaking them
// into its next incarnation. It snapshots the registry under the lock
// and closes outside it (the registerMCPServer discipline: a child
// close can block for seconds). Closes run concurrently and the wait
// is bounded by mcpCloseAllTimeout; a client still closing after the
// bound finishes on its own (every concrete Close is idempotent).
// Idempotent: a second call finds an empty registry. Tools already
// bound to a closed server fail closed; the next load reconnects
// through the Alive fast-path.
func CloseAllMCPServers() error {
	connectedMCPServers.Lock()
	entries := connectedMCPServers.servers
	connectedMCPServers.servers = make(map[string]mcpServerEntry)
	connectedMCPServers.Unlock()

	clients := make([]mcpClient, 0, len(entries))
	seen := make(map[mcpClient]bool, len(entries))
	for _, entry := range entries {
		if !seen[entry.client] {
			seen[entry.client] = true
			clients = append(clients, entry.client)
		}
	}
	if len(clients) == 0 {
		return nil
	}
	errs := make(chan error, len(clients))
	for _, client := range clients {
		go func(c mcpClient) { errs <- c.Close() }(client)
	}
	var firstErr error
	timer := time.NewTimer(mcpCloseAllTimeout)
	defer timer.Stop()
	for range clients {
		select {
		case err := <-errs:
			if err != nil && firstErr == nil {
				firstErr = err
			}
		case <-timer.C:
			return errors.Join(firstErr, errors.New("tool: timed out closing all MCP servers"))
		}
	}
	return firstErr
}

// Approval categories for MCP tools. Every category remains Untrusted in
// the permission engine (explicit approval per call unless a remembered
// rule matches); the category is advisory metadata derived from the
// server's declared annotations or the server's configured
// approval_category, recorded for audit/policy scoping. It never grants
// auto-approval — a remote server's readOnlyHint is a hint, not proof.
const (
	ApprovalUntrusted   = "untrusted"
	ApprovalReadOnly    = "read-only"
	ApprovalDestructive = "destructive"
	ApprovalNetwork     = "network"
	ApprovalExecute     = "execute"
	ApprovalFilesystem  = "filesystem"
	ApprovalOther       = "other"
)

// ApprovalCategoryForAnnotations maps MCP tool annotations to a category.
func ApprovalCategoryForAnnotations(a *mcp.ToolAnnotations) string {
	if a == nil {
		return ApprovalUntrusted
	}
	if a.DestructiveHint != nil && *a.DestructiveHint {
		return ApprovalDestructive
	}
	if a.ReadOnlyHint != nil && *a.ReadOnlyHint {
		return ApprovalReadOnly
	}
	if a.OpenWorldHint != nil && *a.OpenWorldHint {
		return ApprovalNetwork
	}
	return ApprovalUntrusted
}

// MCPTool wraps an MCP server tool as a reflect tool.
type MCPTool struct {
	server           mcpClient
	serverName       string
	toolName         string
	aliases          []string
	remoteName       string
	description      string
	schema           map[string]interface{}
	timeout          time.Duration
	approvalCategory string
}

func NewMCPTool(serverName string, server mcpClient, t mcp.Tool) *MCPTool {
	tsName := fmt.Sprintf("mcp__%s__%s", normalizeNameForMCP(serverName), normalizeNameForMCP(t.Name))
	legacyName := fmt.Sprintf("mcp_%s_%s", serverName, t.Name)
	return &MCPTool{
		server:           server,
		serverName:       serverName,
		toolName:         tsName,
		aliases:          []string{legacyName},
		remoteName:       t.Name,
		description:      fmt.Sprintf("[MCP:%s] %s", serverName, t.Description),
		schema:           t.InputSchema,
		approvalCategory: ApprovalCategoryForAnnotations(t.Annotations),
	}
}

func (m *MCPTool) Name() string                       { return m.toolName }
func (m *MCPTool) Aliases() []string                  { return m.aliases }
func (m *MCPTool) Description() string                { return m.description }
func (m *MCPTool) Parameters() map[string]interface{} { return m.schema }
func (m *MCPTool) MCPServerName() string              { return m.serverName }

// ApprovalCategory returns the tool's approval category (derived from its
// annotations unless the server config overrode it). All categories stay
// Untrusted for permission purposes; see the category constants above.
func (m *MCPTool) ApprovalCategory() string { return m.approvalCategory }

// Untrusted identifies MCP tools as external implementations. Their schema
// describes inputs, not side effects, so registration is never a capability
// declaration for permission purposes.
func (m *MCPTool) Untrusted() bool { return true }

// RiskLevel reports MCP tools as high risk. A remote MCP server is untrusted
// third-party code whose declared schema does not reveal whether the tool
// writes files, executes commands, or performs network calls, so it must not
// default to the "medium" bucket that skips the strongest permission prompts.
func (m *MCPTool) RiskLevel() string { return "high" }

func (m *MCPTool) Execute(ctx context.Context, input json.RawMessage) (string, error) {
	var args map[string]interface{}
	if err := json.Unmarshal(input, &args); err != nil {
		return "", err
	}
	if err := m.validateRequired(args); err != nil {
		return "", err
	}
	if m.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.timeout)
		defer cancel()
	}
	return m.server.CallTool(ctx, m.remoteName, args)
}

// validateRequired enforces the tool's declared JSON-Schema "required" list
// before forwarding LLM-supplied arguments to the remote server, so a
// malformed or partial tool call is rejected locally instead of producing an
// opaque remote failure.
func (m *MCPTool) validateRequired(args map[string]interface{}) error {
	required, ok := m.schema["required"].([]interface{})
	if !ok {
		return nil
	}
	for _, r := range required {
		name, ok := r.(string)
		if !ok {
			continue
		}
		if _, present := args[name]; !present {
			return fmt.Errorf("mcp tool %s: missing required argument %q", m.toolName, name)
		}
	}
	return nil
}

func normalizeNameForMCP(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
			out = append(out, r)
		case r >= 'A' && r <= 'Z':
			out = append(out, r)
		case r >= '0' && r <= '9':
			out = append(out, r)
		case r == '_' || r == '-':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}

// MCPToolOptions carries per-server MCP hardening from config: explicit
// subprocess env (trusted sources only), a call timeout, tool
// include/exclude allowlist, and an approval-category override.
type MCPToolOptions struct {
	Env              map[string]string
	Timeout          time.Duration
	IncludeTools     []string
	ExcludeTools     []string
	ApprovalCategory string
}

// filterMCPTools applies include/exclude patterns to loaded tools. A pattern
// matches the remote tool name, the wire name (mcp__server__tool), or the
// legacy alias (mcp_server_tool). Include (when non-empty) keeps only
// matches; exclude always drops matches.
func filterMCPTools(tools []Tool, include, exclude []string) []Tool {
	if len(include) == 0 && len(exclude) == 0 {
		return tools
	}
	matches := func(t *MCPTool, patterns []string) bool {
		names := []string{t.remoteName, t.toolName}
		names = append(names, t.aliases...)
		for _, p := range patterns {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			for _, n := range names {
				if strings.EqualFold(p, n) {
					return true
				}
			}
		}
		return false
	}
	var out []Tool
	for _, tool := range tools {
		mt, ok := tool.(*MCPTool)
		if !ok {
			out = append(out, tool)
			continue
		}
		if len(include) > 0 && !matches(mt, include) {
			continue
		}
		if matches(mt, exclude) {
			continue
		}
		out = append(out, tool)
	}
	return out
}

func applyMCPToolOptions(tools []Tool, opts MCPToolOptions) {
	for _, tool := range tools {
		if mt, ok := tool.(*MCPTool); ok {
			mt.timeout = opts.Timeout
			if opts.ApprovalCategory != "" {
				mt.approvalCategory = opts.ApprovalCategory
			}
		}
	}
}

// LoadMCPTools connects to an MCP server over stdio and returns reflect tools
// for all its tools.
func LoadMCPTools(ctx context.Context, name, command string, args ...string) ([]Tool, error) {
	return LoadMCPToolsWithOptions(ctx, name, command, MCPToolOptions{}, args...)
}

// LoadMCPToolsWithOptions is LoadMCPTools with per-server env/timeout and
// include/exclude filtering.
//
// Connections are shared process-wide by identity (see mcpServerEntry):
// a repeated load for the same server reuses the live connection and
// spawns no new child, and a load that raced a concurrent first load
// closes its duplicate before binding tools to the winner.
func LoadMCPToolsWithOptions(ctx context.Context, name, command string, opts MCPToolOptions, args ...string) ([]Tool, error) {
	key := stdioMCPIdentity(name, command, opts, args)
	// Fast path: identical live server already connected — list its
	// tools and spawn nothing. A ListTools failure means the shared
	// connection is broken, so evict+close it and fall through to a
	// fresh connect below.
	if entry, ok := lookupMCPServer(name, key); ok {
		if mcpTools, err := entry.listTools(ctx); err == nil {
			return buildMCPTools(name, entry.client, mcpTools, opts), nil
		} else {
			evictMCPServer(name, entry.client)
			_ = entry.client.Close()
		}
	}
	server, err := mcp.ConnectWithOptions(ctx, name, command, mcp.ConnectOptions{Env: opts.Env, Timeout: opts.Timeout}, args...)
	if err != nil {
		return nil, err
	}
	listTools := func(context.Context) ([]mcp.Tool, error) { return server.ListTools() }
	winner, superseded := registerMCPServer(name, key, server, listTools)
	if superseded != nil {
		_ = superseded.Close()
	}
	mcpTools, err := winner.listTools(ctx)
	if err != nil {
		evictMCPServer(name, winner.client)
		_ = winner.client.Close()
		return nil, err
	}
	return buildMCPTools(name, winner.client, mcpTools, opts), nil
}

// buildMCPTools wraps a server's tool list as reflect tools bound to
// client, applying this load's include/exclude filter and per-tool
// options (timeout, approval category).
func buildMCPTools(name string, client mcpClient, mcpTools []mcp.Tool, opts MCPToolOptions) []Tool {
	var tools []Tool
	for _, t := range mcpTools {
		tools = append(tools, NewMCPTool(name, client, t))
	}
	tools = filterMCPTools(tools, opts.IncludeTools, opts.ExcludeTools)
	applyMCPToolOptions(tools, opts)
	return tools
}

// LoadRemoteMCPTools connects to an MCP server over http, sse, or websocket
// and returns reflect tools for all its tools. headers is merged onto every
// outgoing request/handshake by the transport (e.g. a static API key, or an
// auto-injected OAuth bearer token — see internal/mcp/oauth.go).
func LoadRemoteMCPTools(
	ctx context.Context,
	name, serverType, url string,
	headers map[string]string,
) ([]Tool, error) {
	return LoadRemoteMCPToolsWithOptions(ctx, name, serverType, url, headers, MCPToolOptions{})
}

// LoadRemoteMCPToolsWithOptions is LoadRemoteMCPTools with per-server
// timeout and include/exclude filtering. Env does not apply to remote
// transports (headers carry credentials instead).
func LoadRemoteMCPToolsWithOptions(
	ctx context.Context,
	name, serverType, url string,
	headers map[string]string,
	opts MCPToolOptions,
) ([]Tool, error) {
	// Normalize the transport the same way the connect switch below
	// treats it (anything but sse/websocket is streamable HTTP), so
	// identity keys agree across spellings.
	normalizedType := serverType
	switch serverType {
	case "sse", "websocket":
	default:
		normalizedType = "http"
	}
	key := remoteMCPIdentity(name, normalizedType, url, headers)
	// Fast path: identical live server already connected — reuse it
	// without a new initialize handshake. See LoadMCPToolsWithOptions.
	if entry, ok := lookupMCPServer(name, key); ok {
		if mcpTools, err := entry.listTools(ctx); err == nil {
			return buildMCPTools(name, entry.client, mcpTools, opts), nil
		} else {
			evictMCPServer(name, entry.client)
			_ = entry.client.Close()
		}
	}
	var (
		server    mcpClient
		listTools func(ctx context.Context) ([]mcp.Tool, error)
	)
	switch normalizedType {
	case "sse":
		s, err := mcp.ConnectSSE(ctx, name, url, headers)
		if err != nil {
			return nil, err
		}
		server = s
		listTools = func(ctx context.Context) ([]mcp.Tool, error) { return s.ListTools(ctx) }
	case "websocket":
		s, err := mcp.ConnectWS(ctx, name, url, headers)
		if err != nil {
			return nil, err
		}
		server = s
		listTools = func(ctx context.Context) ([]mcp.Tool, error) { return s.ListTools(ctx) }
	default: // "http"
		s, err := mcp.ConnectHTTP(ctx, name, url, headers)
		if err != nil {
			return nil, err
		}
		server = s
		listTools = func(ctx context.Context) ([]mcp.Tool, error) { return s.ListTools(ctx) }
	}
	winner, superseded := registerMCPServer(name, key, server, listTools)
	if superseded != nil {
		_ = superseded.Close()
	}
	mcpTools, err := winner.listTools(ctx)
	if err != nil {
		evictMCPServer(name, winner.client)
		_ = winner.client.Close()
		return nil, err
	}
	return buildMCPTools(name, winner.client, mcpTools, opts), nil
}

// listMCPServers returns every connected MCP server, keyed by the name it
// was registered under.
func listMCPServers() map[string]mcpClient {
	connectedMCPServers.RLock()
	defer connectedMCPServers.RUnlock()
	out := make(map[string]mcpClient, len(connectedMCPServers.servers))
	for name, entry := range connectedMCPServers.servers {
		out[name] = entry.client
	}
	return out
}

func getMCPServer(name string) (mcpClient, bool) {
	connectedMCPServers.RLock()
	defer connectedMCPServers.RUnlock()
	entry, ok := connectedMCPServers.servers[name]
	if !ok {
		return nil, false
	}
	return entry.client, true
}
