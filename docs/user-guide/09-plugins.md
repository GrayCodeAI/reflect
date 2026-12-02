# Plugins

Plugins bundle tools, hooks, skills, and MCP servers into one installable unit
so a team can share automation.

---

## Harness profiles

Reflect resolves its plugin configuration before starting a session. Run
`reflect --dump-config` or `reflect plugin tree` to inspect the slot IDs,
selected implementations, enabled states and configuration. The configuration
includes the arguments passed to command-based models. Changes to a profile take effect on the next invocation.

| Slot | Built-in implementations or controls |
|------|--------------------------------------|
| `model` | `model.relay` uses the configured Relay provider. `model.offline` reports request size locally. `model.command` runs a trusted program. |
| `loop` | `loop.agent` can dispatch tools. `loop.chat` makes a single model turn with tools disabled. |
| `journal` | `journal.memory` saves and restores session events. `journal.transient` keeps live events and omits them from serialized sessions. Conversation messages have their own persistence settings. |
| `prompt` | `prompt.reflect` builds the normal workspace prompt. `prompt.text` takes a `text` configuration field. |
| `tools` | `tools.standard` mounts selected tools. `tools.empty` starts an empty registry. Each native tool has a `tool.<name>` switch. |
| Extensions | `tools.installed`, `tools.host`, `tools.mcp`, `extensions.commands`, `extensions.hooks` and `extensions.skill-invocations` control their respective integrations. |
| Commands and local services | Use `command.<name>` for a top-level CLI command, `slash.<name>` for a built-in chat command, `snapshots.git` for workspace snapshots and `memory.project` for project memory. |

The `default` profile uses Reflect's standard coding setup. `minimal` keeps the
configured model and selects a text-only loop with an empty tool registry.
`offline` adds the local diagnostic model to that setup.

### Apply a patch

Save this as `review.json` and run `reflect --patch review.json plugin tree`.
The same patch applies to `exec` and interactive sessions.

```json
{
  "plugins": [
    {"id": "prompt", "plugin": "prompt.text", "config": {"text": "Review the requested code and explain your findings."}},
    {"id": "tool.Bash", "enabled": false},
    {"id": "journal", "plugin": "journal.transient"}
  ]
}
```

Use `--profile NAME` or `REFLECT_PROFILE=NAME` for a saved profile in
`<config>/harness/profiles/NAME.json`. `REFLECT_CONFIG_DIR` sets the config root.
Reflect applies the built-in template, the named profile, the user's
`<config>/harness/patch.json`, then each explicit `--patch FILE` in command-line
order. Each layer first applies its `bundles` in order, then its own `plugins`.
A bundle name resolves to `<config>/harness/bundles/NAME.json`.
Changing an implementation clears the previous provider's configuration.
An explicit `config` replaces its entire configuration object.

### Run an installed model

From the Reflect checkout, run the following with Python 3 on your path.

```bash
reflect plugin install ./examples/plugins/local-model-example
reflect plugin activate local-model-example
printf '%s\n' '{"bundles":["plugin:local-model-example"]}' > example-profile.json
reflect --profile minimal --patch example-profile.json exec --ephemeral "Hello"
```

The reply includes the model name and the number of messages received. This
example uses a local diagnostic program and requires no provider credentials.
The manifest's `harness_bundle` points to a JSON file inside the package.
A bundle may use `${plugin_root}/model.py` for its own model executable.
Reflect resolves this path inside the installed package. A profile must
explicitly reference the activated package to select its bundle.

A command model runs once per request with the operator's process environment
and the executable's directory as its working directory. It receives one JSON
object on stdin with `version` (currently 1), `model`, `system`, `messages`
and optional `tools`. It writes one JSON object to stdout, such as
`{"text":"Hello"}`. It can return `tool_calls` with unique `id`, `name` and
`arguments` fields for Reflect's normal tool dispatch. Diagnostics go to stderr.
The adapter limits each call to two minutes, 4 MiB of stdout and 8 KiB of stderr.
Treat the model executable as trusted code with access to the conversation.

### Register a native service

Go launchers can register a model factory, turn driver, journal provider, prompt
builder or tool registry with
`github.com/GrayCodeAI/reflect/harness.Run`. Select the implementation in a
profile using the name passed to `Run`. A native prompt builder receives the
session workspace and an evaluation flag. Explicit `--system-prompt` and
`--system-prompt-file` overrides take precedence. A tool factory supplies the
complete tool set for its registry. Reflect applies tool selection and external
tool approval rules to the tools it returns. The sample launcher registers
`loop.transcript-length` and `tools.text`, a registry containing `WordCount`. [Native launcher source](../../examples/plugins/native-launcher/main.go)

```bash
printf '%s\n' '{"plugins":[{"id":"loop","plugin":"loop.transcript-length"}]}' > loop.json
go run ./examples/plugins/native-launcher --profile offline --patch loop.json exec --ephemeral "Hello"
```

Evaluation trials honor the selected model, prompt, turn loop and journal.
Their tool registry is limited to the evaluation workspace. `eval loop --smoke`
uses its scripted model and fixed tools so it can check the grader independently.
[Evaluation guide](../architecture/reflect-harness.md#running-a-coding-agent-evaluation)

Reflect implements this composition model in Go. DeepSeek's ordered bundles
and replaceable services informed its design. [DeepSeek Harness architecture](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/architecture.md)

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
| `<state>/plugins/` (`REFLECT_STATE_DIR`) | User | Trusted automatically |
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

- **User plugins** (`<state>/plugins/`) are trusted automatically.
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
| `harness_bundle` | Optional package-relative JSON bundle selected by `plugin:<name>` in a profile |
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
