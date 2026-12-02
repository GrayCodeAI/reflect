# MCP Servers

MCP (Model Context Protocol) servers extend Reflect with external tools. When
you configure a server, its tools become available to the model alongside
Reflect's built-in tools.

See the [MCP specification](https://modelcontextprotocol.io) for protocol
details.

---

## Configuration

MCP servers are configured under the `mcp_servers` key in `settings.json`:

- Global: `~/.reflect/settings.json`
- Project: `.reflect/settings.json`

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

There is no `enabled` or `env` field on a server entry. A stdio server inherits
Reflect's process environment, so export credentials before starting Reflect:

```bash
export GITHUB_PERSONAL_ACCESS_TOKEN=...
reflect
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

Put the same `mcp_servers` array in `.reflect/settings.json`:

```text
my-project/
  .reflect/
    settings.json
  src/
  ...
```

Project settings are merged over global settings when Reflect starts in that
directory. Project-scoped servers only load when the folder is trusted; see
[Folder Trust](05-configuration.md#folder-trust).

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
