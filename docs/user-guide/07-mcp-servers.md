# MCP Servers

MCP (Model Context Protocol) servers extend Reflect with external tools. When
you configure a server, its tools become available to the model alongside
Reflect's built-in tools.

See the [MCP specification](https://modelcontextprotocol.io) for protocol
details.

---

## Configuration

MCP servers are configured under the `mcp_servers` key in the global
`settings.json` ([where it is](05-configuration.md#settings-file)) only. A project `.reflect/settings.json` cannot
register MCP servers: project settings are stripped to a repository-safe
subset on load, and `mcp_servers` is removed unconditionally (folder trust
does not restore it — see [Project-Scoped Servers](#project-scoped-servers)
below).

`mcp_servers` is an **array** of server objects:

```json
{
  "mcp_servers": [
    {
      "name": "filesystem",
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/path/to/dir"],
      "type": "stdio"
    }
  ]
}
```

### Fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | Yes | Unique server name, used in tool names |
| `command` | string | stdio only | Executable name or path |
| `args` | string[] | No | Arguments passed to the command |
| `type` | string | No | `stdio` (default), `sse`, `http`, or `websocket` |
| `url` | string | remote only | Server URL for `sse`, `http`, or `websocket` |
| `headers` | object | No | HTTP headers for remote transports |
| `client_id` | string | No | Pre-registered OAuth client id |
| `env` | object | No | Explicit environment for a stdio server (see below) |
| `include_tools` | string[] | No | Keep only matching tools (remote name, wire name, or legacy alias) |
| `exclude_tools` | string[] | No | Drop matching tools after inclusion |
| `timeout_seconds` | integer | No | Per-call timeout for this server (0 = default) |
| `approval_category` | string | No | Permission category override: `untrusted` (default), `read-only`, `destructive`, `network`, `execute`, `filesystem`, or `other` (never auto-approves) |

There is no `enabled` field on a server entry. A stdio server does **not**
inherit Reflect's full process environment: the child receives only
allowlisted parent variables (such as `PATH` and `HOME`) plus the entries
declared in `env`, so exporting a credential before starting Reflect is not
enough to pass it through. Declare credentials in `env` instead. Values may
use `{env:VAR}` references, which are expanded from Reflect's own
environment at load; this expansion is only performed for trusted (global)
settings:

```json
{
  "mcp_servers": [
    {
      "name": "github",
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-github"],
      "env": { "GITHUB_PERSONAL_ACCESS_TOKEN": "{env:GITHUB_PERSONAL_ACCESS_TOKEN}" }
    }
  ]
}
```

### stdio Transport (Local Process)

Reflect spawns the process and communicates over stdin/stdout:

```json
{
  "mcp_servers": [
    {
      "name": "filesystem",
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/path/to/dir"]
    }
  ]
}
```

### HTTP/SSE Transport (Remote Server)

```json
{
  "mcp_servers": [
    {
      "name": "linear",
      "type": "http",
      "url": "https://mcp.linear.app/mcp",
      "headers": {
        "Authorization": "Bearer <token>"
      }
    }
  ]
}
```

For remote servers that support OAuth, set `client_id` when the provider
requires a pre-registered client; otherwise Reflect attempts dynamic client
registration when the server advertises it.

---

## Project-Scoped Servers

A project `.reflect/settings.json` cannot register MCP servers. Project
settings are reduced to a repository-safe subset on load
(`projectSafeSettings` in `internal/config/settings.go`), and `mcp_servers`
is stripped unconditionally — trusting the folder does not restore it, so a
cloned repository cannot start servers on your machine via settings. Configure
servers in the global `settings.json` instead.

Projects can still ship MCP servers through a [plugin](09-plugins.md):
plugin-supplied servers go through the separate, consent-gated plugin
mechanism (and plugin servers with `env` overrides are skipped fail-closed).

---

## Tool Naming

MCP tools are namespaced to avoid collisions:

```text
mcp__<server>__<tool>
```

For example, server `filesystem` with tool `read_file` becomes
`mcp__filesystem__read_file`. The tools appear in the normal tool list and can
be called directly by the model; there is no separate discovery command.

---

## Managing Reflect as an MCP Server

Reflect can also act as an MCP server for another client:

```bash
# Run Reflect as an MCP server over stdio
reflect mcp serve

# Print the JSON block that registers Reflect in a client
reflect mcp config
```

`reflect mcp config` writes the client-side configuration block; it does not
manage the servers Reflect connects to. Edit `mcp_servers` in `settings.json`
for that.

---

## Available MCP Servers

A partial list of servers you can configure:

| Server | Transport | Endpoint / Package |
|--------|-----------|--------------------|
| Linear | HTTP (OAuth) | `https://mcp.linear.app/mcp` |
| Sentry | HTTP (OAuth) | `https://mcp.sentry.dev/mcp` |
| Filesystem | stdio | `@modelcontextprotocol/server-filesystem` |
| Git | stdio | `@modelcontextprotocol/server-git` |
| GitHub | stdio | `@modelcontextprotocol/server-github` |
| PostgreSQL | stdio | `@modelcontextprotocol/server-postgres` |
| SQLite | stdio | `@modelcontextprotocol/server-sqlite` |

See the [MCP Server Registry](https://github.com/modelcontextprotocol/servers)
for the full list.

---

## Troubleshooting

**Server fails to start**

- Verify the command is on `PATH` (`which <command>`).
- Run the command manually to see its error output.
- Confirm the server supports the transport you configured.

**Tools do not appear**

- Restart Reflect after editing `settings.json`.
- Check that the server's `name`, `command`/`url`, and `type` are set.
- Look for MCP connection warnings in Reflect's stderr output.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Skills](08-skills.md) | Installing and using skills |
| [Plugins](09-plugins.md) | Multi-component plugins and marketplace |

---

© 2026 GrayCode AI. All rights reserved.
