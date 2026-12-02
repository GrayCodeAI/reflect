# Reflect Examples

Reflect is an AI coding agent that understands your codebase.

## Basic Usage

### Start a chat session

```bash
reflect chat
> Explain how the authentication system works
```

### Generate code

```bash
reflect "Add input validation to the user registration endpoint"
```

### Review changes

```bash
reflect review
```

## Advanced Examples

### Use with skills

```bash
reflect --skill code-review "Review my latest changes"
```

### Analyze codebase

```bash
reflect analyze --depth full
```

### Fix issues

```bash
reflect fix --auto
```

### Headless agent in CI

Copy [reflect-ci-exec.yml](github/reflect-ci-exec.yml) to run `reflect exec --ephemeral --json`
on pull requests (summarize diff, risk list, or your own prompt). Pin your
reflect install step and provider secrets before enabling the job.

### Report CI delivery context

Copy [reflect-delivery-context.yml](github/reflect-delivery-context.yml) to your
repository to report GitHub Actions runs to GrayCode Cloud. Create a dedicated,
revocable device token for CI and keep its endpoint, device ID, project ID, and
token in GitHub Actions secrets.

## MCP Integration

Reflect can use MCP servers for extended capabilities. Configure them as an
`mcp_servers` array in `settings.json` (global `~/.reflect/settings.json` or
project `.reflect/settings.json`):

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

Tools are exposed to the agent as `mcp__filesystem__<tool>`. See
[docs/mcp-servers.md](../docs/mcp-servers.md) for the full schema and the
`reflect mcp serve|config` commands.

## Configuration

Reflect reads `~/.reflect/settings.json` and, after you trust the folder,
`.reflect/settings.json` for project overrides. Model, provider, and permission
settings live there; see the [main README](../README.md) for full
documentation.
