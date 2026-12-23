# MCP Server Configuration

reflect connects to external MCP (Model Context Protocol) servers to extend its
capabilities with additional tools.

## Configuration

MCP servers are configured under the `mcp_servers` array in the global
`settings.json` ([where it is](user-guide/05-configuration.md#settings-file)).

```json
{
  "mcp_servers": [
    {
      "name": "server-name",
      "command": "executable",
      "args": ["arg1", "arg2"],
      "type": "stdio"
    }
  ]
}
```

### Fields

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | Yes | Unique identifier for the server |
| `command` | string | stdio only | Executable name or path |
| `args` | string[] | No | Arguments passed to the command |
| `type` | string | No | Transport: `stdio` (default), `sse`, `http`, `websocket` |
| `url` | string | remote only | URL for remote transports |
| `headers` | map | No | Custom HTTP headers for remote transports |
| `client_id` | string | No | Pre-registered OAuth client id |
| `env` | map | No | Explicit env for a stdio server process (trusted settings only; values may use `{env:VAR}`) |
| `include_tools` | string[] | No | Keep only matching tools (remote name, `mcp__server__tool`, or legacy alias) |
| `exclude_tools` | string[] | No | Drop matching tools after inclusion |
| `timeout_seconds` | int | No | Per-call timeout for this server (0 = default, max 600) |
| `approval_category` | string | No | `untrusted` (default), `read-only`, `destructive`, `network`, `execute`, `filesystem`, `other` — recorded metadata; MCP tools always require approval |

There is no `enabled` field. A stdio server does **not** inherit Reflect's full
process environment — only an allowlist (`PATH`, `HOME`, locale vars, …) plus
the explicit `env` entries above, so provider keys and `REFLECT_*` variables
never leak into server processes. Export per-server credentials via `env`
(or `{env:VAR}` references into Reflect's own environment) instead.

MCP server definitions are consent-gated: Reflect records the approved
command/env/filter set per server in user state, and a server whose
definition changes is withheld until consent is renewed
(`REFLECT_EXTENSION_CONSENT=allow-new` approves declaratively). Project
`.reflect/settings.json` cannot declare MCP servers; plugin-supplied
servers with `env` are skipped fail-closed.

## Transports

### stdio (local process)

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

### HTTP / SSE (remote server)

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

For OAuth-capable remote servers, set `client_id` only when the provider
requires a pre-registered client.

## Project Scope and Trust

Project settings merge over global settings when Reflect starts in that
directory. Project-scoped MCP servers load only after you trust the folder
(`/trust` or `reflect trust add`).

## Tool Naming

MCP tools are namespaced as:

```text
mcp__<server>__<tool>
```

For example, server `filesystem` with tool `read_file` becomes
`mcp__filesystem__read_file`.

## CLI

Reflect does not add or remove MCP servers from the CLI. Edit `mcp_servers` in
`settings.json` directly. The `reflect mcp` command only covers Reflect acting
as an MCP server for another client:

```bash
reflect mcp serve    # run Reflect as an MCP server over stdio
reflect mcp config   # print the client configuration block
```

## Troubleshooting

**Server fails to start:**

- Verify the command is on `PATH`: `which <command>`
- Run the command manually to see its error output
- Confirm the server supports the transport you configured

**Tools not appearing:**

- Restart Reflect after editing `settings.json`
- Check that `name`, `command`/`url`, and `type` are set correctly
- Look for MCP connection warnings on stderr

**Timeout errors:**

- The default tool timeout is 30 seconds
- Long-running tools may need server-side timeout configuration
- Check network connectivity for remote servers
