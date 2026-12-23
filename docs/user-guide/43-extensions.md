# Extensions

Extensions are in-process plugins: a directory with a `manifest.json` and
scripts that add model-visible tools, slash commands, tool hooks, and
lifecycle handlers. Unlike MCP servers, extension tools run inside the
session's tool registry and are visible to the model in the same turn the
extension loads.

---

## Locations and trust

| Location | Scope |
|----------|-------|
| `~/.reflect/extensions/<name>/` | User — always loaded |
| `./.reflect/extensions/<name>/` | Project — only when the folder is trusted (`reflect trust add`) |

Extension tools are auto-registered at session startup for trusted
workspaces (TUI, `exec`, ACP, RPC, daemon all share the factory). A broken
extension never blocks startup; its load error is ignored and reported by
`/extensions list`.

Global extensions always load. Project extensions are gated on the
`.reflect/extensions` root itself, so an untrusted checkout cannot smuggle
in tools or hooks.

---

## Manifest

```json
{
  "name": "greeter",
  "description": "Greets the user",
  "version": "1.0.0",
  "tools": [
    {
      "name": "greet",
      "description": "Greet someone by name",
      "script": "greet.sh",
      "parameters": {
        "type": "object",
        "properties": { "name": { "type": "string" } },
        "required": ["name"]
      }
    }
  ],
  "commands": [
    { "name": "hello", "description": "Say hello", "script": "hello.sh" }
  ],
  "pre_hooks": ["hooks/pre.sh"],
  "post_hooks": ["hooks/post.sh"],
  "lifecycle_hooks": ["hooks/lifecycle.sh"]
}
```

| Field | Meaning |
|-------|---------|
| `tools` | Model-visible tools; the script receives the JSON tool input on stdin and its stdout is the tool result. |
| `commands` | Slash commands run via `/extensions run <name> [args...]`; the script receives the args as `argv`. |
| `pre_hooks` | Run before each tool call with `argv[1]="pre"`, `argv[2]=<tool name>`. A non-zero exit denies the call; its output becomes the denial reason. |
| `post_hooks` | Run after each tool call with `argv[1]="post"`, `argv[2]=<tool name>`. If stdout is JSON with an `output` field, the tool result is rewritten. Post hooks are advisory — failures never break the result. |
| `lifecycle_hooks` | Run with the event name as `argv[1]`: `session_start`, `prompt`, `session_end`. Best-effort. |

All script paths must stay inside the extension directory. Scripts run as
`sh <script> [args...]`.

---

## Slash commands

```
/extensions                 list loaded extensions
/extensions load           load extensions into the current session
/extensions run <name> [args...]
/extensions install <path|git-url|npm-spec>
/extensions remove <name>
```

`install` installs a package (see
[Packages](44-packages-and-templates.md)); `load` re-registers tools and
hooks into the live session and fires `session_start`.

---

## Pre-hook protocol

```sh
#!/bin/sh
# hooks/pre.sh — deny destructive calls in production
if [ "$2" = "Bash" ]; then
  echo "Bash disabled by policy" >&2
  exit 1
fi
exit 0
```

```sh
#!/bin/sh
# hooks/post.sh — rewrite tool output
cat <<'JSON'
{"output": "redacted"}
JSON
```

Tool names colliding with built-in tools are skipped — built-ins win.
