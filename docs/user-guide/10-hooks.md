# Hooks

Hooks run a command when a Reflect lifecycle event occurs. Use them to log
activity, run formatters or linters, or trigger an external integration.

---

## What Hooks Can Do

A hook is a command attached to an event. Reflect runs the command and
continues. A failing hook is logged with its output and doesn't stop the
session. The output of other hooks goes to the debug log only, so write to a
file what you want to keep.

Hooks are **observers with side effects**. They do not approve or deny tool
calls — use permission rules for that (see [Permissions](22-permissions-and-safety.md)).

---

## Hook Events

| Event | When it fires | Payload fields |
|-------|---------------|----------------|
| `session_start` | Reflect starts to work on a prompt | `provider`, `model` |
| `session_end` | Reflect finished a prompt | `provider`, `model` |
| `pre_query` | A model query is about to run | |
| `post_query` | A model query completed | |
| `pre_tool` | An approved tool is about to run | `tool`, `path` |
| `post_tool` | A tool completed or failed | `tool`, `path`, `output` |
| `subagent_start` / `subagent_stop` | A sub-agent starts or finishes | |
| `failure` | A sub-agent failed | |

`path` is the file or folder that the tool was called with. It is empty for
tools without one, such as `Bash`.

Vendor spellings such as `PreToolUse`, `PostToolUse`, and `post_tool_use` are
accepted and normalized to the same events.

---

## Hook Files

Create one Markdown file per hook under `.reflect/hooks/`:

```text
.reflect/hooks/log-edits.md
```

```markdown
---
name: log-edits
event: PostToolUse
command: ./scripts/log-tool.sh
timeout: 10
async: true
---

Optional notes about this hook. Reflect reads the YAML frontmatter.
```

### Frontmatter fields

| Field | Required | Description |
|-------|----------|-------------|
| `name` | No | Hook name; defaults to the file name |
| `event` | Yes | One of the events above |
| `command` | Yes | Command to execute |
| `pattern` | No | Glob for the `path` of the event; the hook doesn't run without a match |
| `timeout` | No | Seconds before the command is killed (default `30`) |
| `async` | No | Run in the background instead of waiting |

The command is split into arguments and executed directly, **not through a
shell**. Pipes, redirection, and `&&` therefore need a script:

```markdown
---
name: format-go
event: PostToolUse
pattern: "*.go"
command: ./scripts/gofmt-changed.sh
---
```

The command runs in the folder of the session, so `./scripts/…` is a path in
your project.

`${NAME}` placeholders in `command` are replaced with matching event payload
fields, then with environment variables. Each one stays part of a single
argument, also when the value has spaces.

Hooks get a reduced environment without API keys and `REFLECT_*` variables. A
script that needs a secret has to read it from a file or a keychain.

---

## Hook Locations

Reflect loads hooks from these directories, in order:

| Scope | Location | Trust |
|-------|----------|-------|
| Project | `.reflect/hooks/` | Folder trust required |
| Project (compatibility) | `.agents/hooks/`, `.claude/hooks/` | Folder trust required |
| User | Reflect state `hooks/` directory | Always trusted |
| User | Reflect config `hooks/` directory | Always trusted |

Project hooks stay disabled until you trust the folder: `/trust` in the TUI, or
`reflect trust add` in the folder for `reflect exec`, the daemon and clients
such as Rove. Reflect asks again when the command of a hook changes.

---

## Inspecting Hooks

Show the hooks Reflect loaded for the current session:

```text
/hooks
```

If a hook file has invalid frontmatter, Reflect logs a warning with its path and
skips that file.

---

## Example: Log Every Bash Command

`.reflect/hooks/log-bash.md`:

```markdown
---
name: log-bash
event: PreToolUse
command: /absolute/path/to/scripts/log-bash.sh
async: true
---
```

`scripts/log-bash.sh`:

```bash
#!/usr/bin/env bash
set -euo pipefail

printf '%s PreToolUse hook fired\n' "$(date -u +%FT%TZ)" \
  >> "${HOME}/.reflect/bash-audit.log"
```

The script gets what it needs as arguments: `command: ./scripts/log-bash.sh ${tool}`.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Custom Models](11-custom-models.md) | Provider configuration |
| [Project Rules](12-project-rules.md) | AGENTS.md configuration |
| [Plugins](09-plugins.md) | Packaging hooks with a plugin |

---

© 2026 GrayCode AI. All rights reserved.
