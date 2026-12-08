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
| `application` | `app.cli` starts the normal CLI. `app.web`, `app.acp` and `app.headless` select the default entry point. Explicit subcommands still work. |
| `shell` | `shell.settings` uses Reflect’s configured Bash backend. `shell.sandbox` accepts a `mode` and optional container `image`. `shell.e2b` runs each Bash call in a new hosted sandbox. A Go `Plugin.Shell` can supply its own foreground shell. |
| `title` | `title.journal` derives the title from session history. `title.model` uses the selected model with a journal fallback. Run `reflect sessions title SESSION_ID` to save a new title. |
| `model` | `model.relay` uses the configured Relay provider. `model.offline` reports request size locally. `model.command` runs a trusted program. |
| `loop` | `loop.agent` can dispatch tools. `loop.chat` makes a single model turn with tools disabled. |
| `journal` | `journal.memory` saves and restores session events. `journal.transient` keeps live events and omits them from serialized sessions. Conversation messages have their own persistence settings. |
| `prompt` | `prompt.reflect` builds the normal workspace prompt. `prompt.text` takes a `text` configuration field. |
| `tools` | `tools.standard` mounts selected tools. `tools.empty` starts an empty registry. Each native tool has a `tool.<name>` switch. |
| `program` | `program.off` is the default. `program.wasm` adds a tool that runs WASI modules with an explicit list of nested tools. |
| Extensions | `tools.installed`, `tools.host`, `tools.mcp`, `extensions.commands`, `extensions.hooks`, `extensions.skill-invocations` and `extensions.web` control their respective integrations. |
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

### Run Bash in E2B

Supply an E2B account key to the Reflect process through `E2B_API_KEY`.
Save the following JSON as `e2b.json`, then start `reflect --patch e2b.json`.
Inspect the selection with `reflect --patch e2b.json plugin tree`. Inspecting
the tree makes no cloud requests.

```json
{
  "plugins": [{
    "id": "shell",
    "plugin": "shell.e2b",
    "config": {"template": "base", "timeout_seconds": 300}
  }]
}
```

Each foreground Bash call provisions an E2B sandbox from the template, sends
the command, collects stdout, stderr and the exit status, then deletes the
sandbox. Cancellation also triggers deletion. The provider sets the remote
timeout as a fallback if a network interruption prevents cleanup. Live
execution consumes the E2B account's sandbox usage.

Shell commands see the template's filesystem. Set `remote_cwd` to an absolute
Linux directory already present in that template. To work on a repository,
provide its contents in the template or fetch them as part of the command.
Changes to remote files last for that one call. Reflect's file tools and
terminal continue to use the local workspace. A configured local sandbox
policy blocks conflicting cloud execution.

The adapter targets public E2B hosting and envd 0.3.0 or newer. Its tests replay
the provisioning, Connect JSON process stream, and cleanup contracts from the
pinned official SDK. [Sandbox lifecycle](https://github.com/e2b-dev/E2B/blob/b0b52c8576a890b1d3c27bbc03b00f1d1aabee25/packages/js-sdk/src/sandbox/sandboxApi.ts)
and [command protocol](https://github.com/e2b-dev/E2B/blob/b0b52c8576a890b1d3c27bbc03b00f1d1aabee25/packages/js-sdk/src/sandbox/commands/index.ts).

### Compose a named preset

A preset groups plugin bindings, and can include other presets. Save the following in a profile, bundle or patch.

```json
{
  "presets": {
    "read-only-chat": {
      "plugins": [
        {"id": "tools", "plugin": "tools.empty"},
        {"id": "loop", "plugin": "loop.chat"}
      ]
    },
    "local-chat": {
      "use": ["read-only-chat"],
      "plugins": [{"id": "model", "plugin": "model.offline"}]
    }
  }
}
```

Run `reflect --patch presets.json --preset local-chat plugin tree` to inspect the selection. Repeat `--preset` to compose selections in order. The selected presets apply after the named profile's bindings and before the home and CLI patches. An overlay can update individual rows of an existing preset by ID. Giving a preset a new `use` array replaces its inherited list.

The `web`, `headless`, `acp`, `sdk`, and `sdk-minimal` profiles select built-in application providers. For example, `reflect --profile sdk` serves ACP on stdio, and `reflect --profile headless "explain this function"` runs a one-shot task. A Go host can define a different entry point with `harness.Plugin.Application`. [Reflect SDK](../../sdk/README.md)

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

### Add a service and depend on it

An activated package can ship executable services for the standard Reflect
binary. The sample package builds a code-review prompt from two services.
Run it from the Reflect checkout with Python 3 available.

```bash
reflect plugin install ./examples/plugins/service-prompt
reflect plugin activate service-prompt
printf '%s\n' '{"bundles":["plugin:service-prompt"]}' > review-services.json
reflect --profile offline --patch review-services.json plugin tree
reflect --profile offline --patch review-services.json exec --ephemeral "Inspect this session"
```

The tree shows the prompt depending on `review.prompt`, which depends on
`review.style`. The offline diagnostic exercises setup without an API key.
Use your inference profile to generate a review. [Sample manifest and bundle](../../examples/plugins/service-prompt/plugin.json)

Each row binds a namespaced instance ID to a registered implementation.
An ID such as `review.style` can be introduced directly in a profile. Use
lowercase dot-separated names outside Reflect's built-in namespaces.
`package.<package-name>.<service-name>` selects a service declared in an active
package. Higher layers can reconfigure, replace, or disable its row. A
`requires` declaration names the **row ID**, so its consumers follow a
replacement automatically. `prompt.service` uses the string supplied by the
row named in its `config.service` field.

Package service declarations take `name`, a package-relative `command`,
optional `args`, and optional `requires`. Reflect starts the executable with
one JSON object on stdin. The fields are `version` (1), `phase` (`"start"`),
`config`, and `dependencies` keyed by the declared row IDs. One JSON value
on stdout becomes the service value. An optional `stop_args` array runs the
same executable on teardown with `phase: "stop"` and the started `value`.
An empty array invokes it without arguments. Services that acquire external
resources should handle a stop with a null value following a failed start.
Package executables run with the operator's environment and OS permissions.
Each process has a 30-second deadline, a 1 MiB stdout limit and an 8 KiB stderr
limit. A service instance lives for one invocation. A daemon shares its
invocation services across its client sessions.

Go code can provide a service directly with `harness.Plugin.Service`. Consumers
declare `Requires` and call `harness.LookupService[T](scope, id)` during
`Setup` or service startup. Register cleanup with `scope.OnClose` immediately
after acquiring a resource. The native launcher example includes a
`prompt.greeting` provider that consumes an `example.greeting` service.
[Go example](../../examples/plugins/native-launcher/main.go)

Reflect checks for missing dependencies and cycles before invoking a factory.
Inspection with `--dump-config` or `plugin tree` does not start services.
A failed start releases the resources already acquired. On shutdown, consumers
close before providers. Cleanup functions within one service run in reverse
registration order.

In chat, `/plugins services` lists live services. `/plugins unload ID` releases
that service and its dependents for the current invocation. Services backing
an active model, loop, journal, prompt or tool registry live until the host
exits. Edit the profile to change the next launch. Embedded Go hosts can use
`harness.MountServices`, `Unload`, and `Close` to manage their own graph.

After editing a service row, run `/plugins reload ID` to apply its current
profile binding. Use `/plugins reload ID --cascade` when other services consume
it. Reflect checks package trust, dependencies and active child leases before it
stops anything. It closes consumers first, starts the new providers first and
publishes the changed profile after the group starts. If startup fails and
cleanup succeeds, Reflect attempts to restore the previous group. A cleanup
failure leaves the affected services inactive. An active host component or a
child realm borrowing a member of the group must release it before reload.
Embedded Go hosts can supply the replacement specs to `runtime.ReplaceGroup`.

The browser's `document.preview` slot selects `document.local` by default.
A Go host can register a `harness.Plugin` with a `Document` function and select
its name in that slot. It receives the format and bytes chosen in the browser,
and returns a `harness.DocumentView` with text, table sections or raster bytes.
Setting the slot's `enabled` field to `false` disables both its control and
authenticated preview requests.

Native plugins can call `harness.MountSessionRealm(sessionID, imports, specs...)`
after invocation startup to create session-private services. Standalone Go
hosts can call `runtime.MountRealm(name, imports, specs...)`. List the parent
row IDs the child may borrow in `imports`, then name the dependencies each
factory needs in its own `Requires`. Two sessions may each define a service
called `formatter`. Close a session's returned runtime to release its instances.
`/plugins realms` lists the invocation's direct children in mount order.
Invocation shutdown closes any remaining children in reverse mount order.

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

### Generate a team index

Pass the package directories or `plugin.json` files you want people to discover.

```bash
reflect plugin marketplace generate ./go-review ./notes/plugin.json -o index.json
reflect plugin marketplace add team-local ./index.json
reflect plugin marketplace list
```

Each package supplies its name, description and version. Its `repository` field
accepts a credential-free HTTPS Git URL or a GitHub `owner/repo` shorthand.
If omitted, Reflect reads the package root's Git origin. The installation
repository must contain the package's `plugin.json` at its root.

Generation reads local metadata, sorts entries by name and rejects duplicate
names case-insensitively. Omit `-o` to write JSON to standard output. Local
sources reread the index on each listing. To share the index, serve the same
JSON at an HTTP(S) URL and register that URL. The indexed version describes
the local manifest. Installation clones the repository's current default branch
and checks the package name.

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
| `services` | Lifecycle-managed package executables with optional service dependencies and stop arguments |
| `harness_bundle` | Optional package-relative JSON bundle selected by `plugin:<name>` in a profile |
| `tools` | Tool definitions with `name`, `description`, `command`, `args`, `input_schema`, `timeout_seconds` |
| `hooks` | `event`, `command`, `async`, `priority` |
| `dependencies` | Other plugin names required |
| `web_cards` | Browser cards with a title and plain-text body or optional chat draft |
| `components` | Optional overrides for `skills_dir`, `hooks_dir`, `mcp_file`, inline `mcp` |

Hook `event` values use the same names as [Hooks](10-hooks.md), for example
`pre_tool`, `post_tool`, `session_start`.

### Browser contributions

In `reflect web`, **Harness plugins** shows the running profile's bindings and
activated packages. A package can contribute a card by declaring `web_cards`
in its manifest.

```json
{
  "name": "team-review",
  "version": "1.0.0",
  "web_cards": [{
    "title": "Review a change",
    "body": "Check the current diff against the repository's review guidelines.",
    "draft": "Review the current diff and identify any missing regression tests."
  }]
}
```

**Add to draft** appends the suggested text to the composer. The user can edit it
and choose **Send**. The browser displays card fields as plain text. Opening the
plugins view rereads activation and trust for the workspace where Reflect
started. Profiles can disable contributed cards through the `extensions.web`
slot. The minimal and offline profiles disable this slot by default.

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

### Add a Go CLI command

A native launcher can register a `harness.Plugin` with a `Command` that supplies its CLI name, description and `Run` callback. The callback receives the arguments, working directory, standard streams and the selected row's JSON configuration. Register a `ValidateConfig` callback for providers that accept configuration.

The first registered provider for a new command supplies its default implementation. A profile can select a different registered provider for that command or disable its `command.NAME` row. Reflect releases the command registration when the invocation ends.

The optional `program.wasm` provider mounts `RunCode` and gives its WebAssembly programs scoped access to selected tools. [Program tools](42-programs.md)
