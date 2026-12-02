# Hooks

Hooks run a command when a Reflect lifecycle event occurs. Use them to log
activity, run formatters or linters, or trigger an external integration.

---

## What Hooks Can Do

A hook is a command attached to an event. Reflect runs the command and
continues; hook output goes to Reflect's stdout/stderr, and a failing hook is
logged without stopping the session.

Hooks are **observers with side effects**. They do not approve or deny tool
calls — use permission rules for that (see [Permissions](06-permissions.md)).

---

## Hook Events

| Event | When it fires |
|-------|---------------|
| `session_start` | A session starts |
| `user_prompt_submit` | You submit a prompt |
| `user_prompt_queued` | A prompt is queued while the agent is busy |
| `turn_started` | An agent turn begins |
| `pre_query` | A model query is about to run |
| `post_query` | A model query completes |
| `pre_tool` | A tool is about to run |
| `post_tool` | A tool completed |
| `post_tool_failure` | A tool failed |
| `pre_compact` / `post_compact` | Around context compaction |
| `file_changed` | A file changed (`pattern` is matched against the path) |
| `permission_ask` / `permission_result` | A permission prompt is raised / answered |
| `subagent_start` / `subagent_stop` | A subagent starts or finishes |
| `task_started` | A background task starts |
| `session_heartbeat` | A periodic session liveness event |
| `stop` / `stop_failure` | A turn stops, or stopping fails |
| `failure` | The run fails |
| `interrupt` | The user interrupts a turn |
| `notification` | Reflect emits a notification |
| `test_result` | A test run reports a result |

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
| `pattern` | No | Glob matched against a `path` payload field |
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

`${NAME}` placeholders in `command` are replaced with matching event payload
fields, then with environment variables. For anything more complex, read the
environment inside the script.

Project hooks inherit the environment of the Reflect process, so export any
secret or token before starting Reflect rather than putting it in the hook file.

---

## Hook Locations

Reflect loads hooks from these directories, in order:

| Scope | Location | Trust |
|-------|----------|-------|
| Project | `.reflect/hooks/` | Folder trust required |
| Project (compatibility) | `.agents/hooks/`, `.claude/hooks/` | Folder trust required |
| User | Reflect state `hooks/` directory | Always trusted |
| User | Reflect config `hooks/` directory | Always trusted |

Project hooks stay disabled until you trust the folder. In the TUI:

```text
/trust
```

---

## Inspecting Hooks

Show the hooks Reflect loaded for the current session:

```text
/hooks
```

If a hook file has invalid frontmatter, Reflect prints a warning and skips that
file. Check the warning text for the file path and parse error.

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

Use an absolute path (or a path relative to the working directory Reflect was
started in) so the hook resolves consistently. Hooks do not receive a stable
per-event environment contract, so keep them self-contained.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Custom Models](11-custom-models.md) | Provider configuration |
| [Project Rules](12-project-rules.md) | AGENTS.md configuration |
| [Plugins](09-plugins.md) | Packaging hooks with a plugin |

---

© 2026 GrayCode AI. All rights reserved.
