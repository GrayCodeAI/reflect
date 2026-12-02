# Plugins

Plugins bundle tools, hooks, skills, and MCP servers into one installable unit
so a team can share automation.

---

## What a Plugin Contains

A plugin is a directory with a `plugin.json` manifest at its root. It can also
ship convention-based component directories:

```text
my-plugin/
  plugin.json        # Manifest (required)
  skills/            # Optional skills (each with SKILL.md)
  hooks/             # Optional hook Markdown files
  mcp.json           # Optional MCP server specs
```

A plugin can define tools (subprocess commands), event hooks, and MCP servers
directly in `plugin.json`, and can ship skills on disk.

---

## Plugin Locations

Reflect discovers plugins from these locations, in priority order:

| Location | Scope | Trust |
|----------|-------|-------|
| `REFLECT_MANAGED_PLUGINS` and `<config>/managed/plugins` | Managed | Highest priority |
| `~/.reflect/plugins/` | User | Trusted automatically |
| `.reflect/plugins/` | Project | Folder trust required |

When two plugins share a name, the higher-priority scope wins.

---

## CLI Management

The command is `reflect plugin` (singular):

```bash
# List installed plugins
reflect plugin list

# Install from GitHub (owner/repo or URL) or a local directory
reflect plugin install owner/repo
reflect plugin install /path/to/local/plugin

# Inspect a plugin's components
reflect plugin inspect my-plugin

# Activate, deactivate, or reload
reflect plugin activate my-plugin
reflect plugin deactivate my-plugin
reflect plugin reload my-plugin

# Show status and logs
reflect plugin status
reflect plugin logs my-plugin

# Uninstall (deactivate and remove from disk)
reflect plugin uninstall my-plugin

# Scaffold a new plugin
reflect plugin create my-plugin
```

There is no `update`, `search`, or `--trust` flag. Project plugins become
available once the folder is trusted (`/trust` or `reflect trust add`).

In the TUI, `/plugins` and `/plugin` list installed plugins.

---

## Marketplace

Marketplaces are JSON indexes you add as sources:

```bash
# Add a source
reflect plugin marketplace add team https://example.com/plugins/index.json

# List configured sources
reflect plugin marketplace sources

# List plugins across sources
reflect plugin marketplace list

# Install by marketplace name
reflect plugin marketplace install go-review
```

---

## Trust Model

- **User plugins** (`~/.reflect/plugins/`) are trusted automatically.
- **Project plugins** (`.reflect/plugins/`) require folder trust before they
  load, because plugins can execute code through tools, hooks, and MCP servers.

---

## plugin.json Manifest

```json
{
  "name": "my-plugin",
  "version": "1.0.0",
  "description": "Team development tools",
  "author": "Example Team",
  "license": "MIT",
  "mode": "subprocess",
  "tools": [
    {
      "name": "hello",
      "description": "Print a greeting",
      "command": "./bin/hello",
      "args": [],
      "input_schema": {
        "type": "object",
        "properties": {
          "message": { "type": "string" }
        }
      },
      "timeout_seconds": 30
    }
  ],
  "hooks": [
    {
      "event": "post_tool",
      "command": "./bin/on-post-tool",
      "async": true,
      "priority": 100
    }
  ],
  "permissions": []
}
```

| Field | Description |
|-------|-------------|
| `name` | Required, unique plugin name |
| `version` | Plugin version |
| `mode` | `subprocess` (default) or `daemon` |
| `entrypoint` | Binary path for daemon mode |
| `tools` | Tool definitions with `name`, `description`, `command`, `args`, `input_schema`, `timeout_seconds` |
| `hooks` | `event`, `command`, `async`, `priority` |
| `dependencies` | Other plugin names required |
| `components` | Optional overrides for `skills_dir`, `hooks_dir`, `mcp_file`, inline `mcp` |

Hook `event` values use the same names as [Hooks](10-hooks.md), for example
`pre_tool`, `post_tool`, `session_start`.

### Component Overrides

If you do not use the conventional layout, point at your directories:

```json
{
  "name": "my-plugin",
  "version": "1.0.0",
  "description": "Custom layout",
  "components": {
    "skills_dir": "capabilities/skills",
    "hooks_dir": "automation/hooks",
    "mcp_file": "config/mcp.json"
  }
}
```

---

## Security

Plugins execute code. Only install plugins you trust, and review `plugin.json`
and any referenced scripts before activating a project plugin. Reflect's plugin
scanner flags common risky patterns, but it is not a sandbox.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Hooks](10-hooks.md) | Event-driven automation |
| [MCP Servers](07-mcp-servers.md) | External tool servers |
| [Skills](08-skills.md) | Installing and using skills |

---

© 2026 GrayCode AI. All rights reserved.
