# Headless Mode and Scripting

Headless mode runs Reflect non-interactively from the command line. It accepts a prompt, executes tools, and returns results — ideal for automation and CI/CD.

---

## Basic Usage

Pass a prompt to run headless:

```bash
reflect -p "Your prompt here"
```

Reflect processes the prompt and prints the result to stdout.

---

## Output Formats

### plain (default)

Human-readable text:

```bash
reflect -p "Summarize this codebase"
```

### json

Single JSON object after completion:

```bash
reflect -p "Summarize this codebase" --output-format json | jq -r '.result'
```

Output includes:
- `result` — The answer
- `is_error`, `errors` — Whether the run failed, and why
- `session_id` — Session ID for resuming
- `total_cost_usd` — What the session has cost, or `null` if a model has no listed price

`reflect exec --output-format json` has other names: `response`, `exit_code`,
`error`, `stop_reason`, `session_id`, `model`, `tokens_in`, `tokens_out`,
`cost_usd`, `turns_taken` and `duration`.

### stream-json

NDJSON events in real time:

```bash
reflect -p "Summarize" --output-format stream-json | jq -r 'select(.type=="content") | .content'
```

Event types:
- `content` — Response chunk
- `tool_use` / `tool_result` — Tool lifecycle events
- `usage` — Tokens of a model request
- `result` — Always the last event, with the same fields as `json`

---

## Model and Provider

`--model` names the model of a run. Reflect uses it with the provider that has
it, and `--provider` says which one if there are several:

```bash
reflect exec --model claude-sonnet-5-6 "Fix the failing test"
reflect exec --provider openrouter --model openai/gpt-4o "Fix the failing test"
reflect exec --provider ollama --model qwen3-coder "Fix the failing test"
```

Without `--model` a run uses the model that you have chosen with
`reflect config model`.

---

## Session Management

### Named Session

Each `reflect -p` creates a fresh session by default. To continue a session:

```bash
# Get session ID
reflect -p "Initial prompt" --output-format json | jq -r '.session_id'

# Resume the session
reflect -p "Follow-up" --resume <session-id>
```

### Continue Most Recent

```bash
reflect -p "Continue" --continue
```

---

## Tool Filtering

Restrict available tools:

```bash
# Allow only read tools
reflect -p "Explain this" --tools "Read,Grep,LS"

# Deny specific tools
reflect -p "Review" --disallowed-tools "Bash,WebSearch"
```

---

## Permission Rules

Control tool permissions:

```bash
# Allow shell commands through the explicit tool policy flag
reflect -p "Build" --allowed-tools "Bash(git:*) Bash(npm:*)"

# Deny dangerous commands
reflect -p "Clean" --disallowed-tools "Bash(rm:*) Bash(sudo:*)"
```

---

## Autonomy

Nobody can approve a tool call in a headless run. A call that needs approval is
refused, the model is told so, and the run goes on.

| Level | What runs |
|-------|-----------|
| `semi-auto` (default) | Reads, edits in the workspace, and commands that are harmless or usual for a build, such as `go test` |
| `yolo` | Everything except destructive commands, `never_allow` rules, and [commands that always need you](22-permissions-and-safety.md#commands-that-always-need-you), such as `$(…)` and `sudo` |
| `manual` | Only what a permission rule allows |

`reflect exec` takes the level as `--auto`:

```bash
reflect exec "Fix the failing test"
reflect exec --auto yolo "Fix the failing test and commit"
```

`reflect -p` uses the level of the settings. To run everything, set
`REFLECT_DANGEROUSLY_SKIP_PERMISSIONS=1` and add the flag:

```bash
reflect -p "Format all files" --dangerously-skip-permissions
```

**Warning:** Use `yolo` only where the agent can do no harm.

---

## Limits and Interruptions

`--max-turns 20` and `--timeout 10m` end a run that takes too long. A run that
did not finish its task exits with a code other than 0 and says why.

`Ctrl+C`, `SIGTERM` or a closed terminal end the run and every command that it
started. The session is saved, and Reflect prints how to continue it. A second
signal ends Reflect at once.

---

## CI/CD Integration

### Pre-Commit Hook

```bash
#!/bin/bash
reflect -p "Review staged changes for bugs. Reply OK if fine." \
  --output-format json | jq -r '.result' | grep -q "^OK" || exit 1
```

### Code Review

```bash
reflect -p "Review the last commit for security issues" \
  --output-format json | jq -r '.result' > review.md
```

### Batch Processing

```bash
for file in src/*.go; do
  reflect -p "Format $file"
done
```

---

## Environment Variables

```bash
export OPENAI_API_KEY="sk-..."       # provider key, used because of the next line
export REFLECT_ENV_KEYS=1            # same as --env-keys
export REFLECT_CONFIG_DIR="/path"    # settings
export REFLECT_STATE_DIR="/path"     # sessions and other state
```

Without `REFLECT_ENV_KEYS=1` or `--env-keys` only keys from the keychain count.
See [Authentication](02-authentication.md#keys-from-the-environment).

There is no log-file environment variable; the daemon writes its log to a
fixed `daemon.log` under its run directory (`DaemonRunDir()/daemon.log`).

---

## Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Success |
| `1` | The task isn't finished, for example because of a turn limit or failing checks, or another error |
| `2` | Wrong flags or arguments |
| `3` | The provider didn't accept the key |
| `4` | The provider is down or can't be reached |
| `5` | Too many requests, or the provider account needs credits |
| `6` | A time limit |
| `7` | A tool or an MCP server failed |
| `8` | A policy or a permission stopped it |
| `9` | A setting is wrong, or no model is chosen |
| `10` | The prompt is too long for the model |
| `11` | The provider has no such model |
| `12` | The disk is full |
| `130` | Interrupted (SIGINT) |
| `143` | Terminated (SIGTERM) |

`exit_code` in the JSON output is the same number. A script can wait and try
again after `4` and `5`, and has to ask somebody after `3`, `9` and `11`.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Agent Mode](15-agent-mode.md) | Agent configuration |
| [Subagents](16-subagents.md) | Parallel agent sessions |

---

© 2026 GrayCode AI. All rights reserved.
