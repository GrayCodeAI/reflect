# MCP Server Configuration

reflect connects to external MCP (Model Context Protocol) servers to extend its
capabilities with additional tools.

## Configuration

MCP servers are configured under the `mcp_servers` array in `settings.json`
(global: `~/.reflect/settings.json`, project: `.reflect/settings.json`).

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

There is no `enabled` or `env` field. A stdio server inherits Reflect's process
environment, so export credentials before starting Reflect.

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
