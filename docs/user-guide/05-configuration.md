# Configuration

Reflect reads configuration from settings files, environment variables, and has defaults for all options. This document covers the common configuration options.

---

## Precedence

Configuration is resolved in this order (highest priority first):

1. **Command-line options** (e.g., `--provider`, `--model`)
2. **`--settings`**, a JSON object or a file for one run
3. **Environment variables** (only where one is documented; there is no general rule)
4. **Project settings** (`.reflect/settings.json`; what could loosen your own
   settings is ignored: model, provider, permissions, sandbox, MCP servers,
   custom providers)
5. **Your settings** (the settings file)
6. **Built-in defaults**

---

## Settings File

| System | Location |
|--------|----------|
| Linux | `~/.config/reflect/settings.json` |
| macOS | `~/Library/Application Support/reflect/settings.json` |
| any, with `REFLECT_CONFIG_DIR` set | `$REFLECT_CONFIG_DIR/settings.json` |

`reflect config` prints the location. The other pages call it the global
`settings.json`. Reflect writes to it when you save changes via `/config` or
`/autonomy save`.

### Basic Settings

```json
{
  "theme": "tokyo-night",
  "auto_lint": true,
  "max_budget_usd": 5,
  "usage_limits": { "max_steps": 100, "wall_clock_seconds": 1800 }
}
```

The provider and the model are not in this file. Choose them with `/config`,
`reflect config provider NAME` and `reflect config model NAME`, or for one run
with `--provider` and `--model`.

### Permissions

```json
{
  "autonomy": 2,
  "auto_allow": ["Read", "Bash(git status:*)"],
  "never_allow": ["Bash(git push:*)"]
}
```

`autonomy` is `0` for Manual, `2` for Semi-auto (the default) and `4` for YOLO.
A rule in `never_allow` counts in every mode, also in YOLO. See
[Permissions and Safety](22-permissions-and-safety.md).

### Sandbox

```json
{
  "sandbox": "bwrap",
  "sandbox_preset": "workspace-write"
}
```

Shell commands then run in the sandbox instead of directly on the computer. See
[Execution & Permissions](18-execution-and-permissions.md#sandbox).

### Custom Providers

Any server with an OpenAI-compatible interface:

```json
{
  "custom_providers": [
    {
      "name": "my-server",
      "base_url": "https://models.example.com/v1",
      "api_key_env": "MY_SERVER_KEY",
      "model": "my-model"
    }
  ]
}
```

See [Custom Models](11-custom-models.md).

---

## Environment Variables

Key environment variables for configuration.

### Authentication

Reflect uses these keys only with `--env-keys` or `REFLECT_ENV_KEYS=1`. See
[Authentication](02-authentication.md#keys-from-the-environment).

| Variable | Description |
|----------|-------------|
| `REFLECT_ENV_KEYS` | `1` uses provider keys from the environment |
| `XAI_API_KEY` | xAI API key |
| `ANTHROPIC_API_KEY` | Anthropic API key |
| `OPENAI_API_KEY` | OpenAI API key |
| `GEMINI_API_KEY` | Google Gemini API key |
| `OPENROUTER_API_KEY` | OpenRouter API key |
| `OLLAMA_BASE_URL` | Ollama endpoint (no key required) |

### Features

| Variable | Description |
|----------|-------------|
| `REFLECT_Y0_FOLDER_TRUST` | Folder trust feature flag (default: `1`) |
| `REFLECT_Y0_MARKETPLACE` | Marketplace feature flag (default: `1`, set `0` to disable remote installs) |
| `REFLECT_DEPLOYMENT_ROUTING` | Not an environment variable: set `deployment_routing` in `settings.json` |

### Paths

| Variable | Description |
|----------|-------------|
| `REFLECT_HOME` | Harness home override used by identity only (default: `~/.reflect`); most config paths honor `REFLECT_CONFIG_DIR` / `REFLECT_STATE_DIR` / `REFLECT_CACHE_DIR` instead |

---

## Project Configuration

Place configuration in `.reflect/` within your repository:

| File | Purpose |
|------|---------|
| `.reflect/settings.json` | Project settings (autonomy, rules) |
| `.reflect/lsp.json` | LSP server configuration |
| `AGENTS.md` | Project instructions |

---

## MCP Servers

Configure MCP servers in the global `settings.json` only — a project
`.reflect/settings.json` cannot register MCP servers (stripped by
`projectSafeSettings`; project automation additionally requires folder trust,
see below):

```json
{
  "mcp_servers": [
    {
      "name": "github",
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-github"],
      "env": { "GITHUB_PERSONAL_ACCESS_TOKEN": "ghp_xxx" }
    },
    {
      "name": "postgres",
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-postgres", "postgresql://..."]
    }
  ]
}
```

---

## Folder Trust

Folder trust controls whether project automation (hooks, plugins, MCP, LSP) can run.

### Trust Commands

```
/trust status           # Is this folder trusted?
/trust add              # Trust it
/trust remove           # Stop trusting it
```

In a shell it is `reflect trust add [path]`, also `check`, `list` and `remove`.
Programs that start Reflect, such as an editor, a terminal or a CI job, can't
ask, so trust the folder there before you start them.

Projects must be trusted before their hooks, plugins, MCP servers, or LSP servers can execute.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Theming](06-theming.md) | TUI appearance and themes |
| [MCP Servers](07-mcp-servers.md) | External tool integrations |
| [Skills](08-skills.md) | Installing and using skills |
| [Plugins](09-plugins.md) | Multi-component plugins and marketplace |

---

© 2026 GrayCode AI. All rights reserved.
