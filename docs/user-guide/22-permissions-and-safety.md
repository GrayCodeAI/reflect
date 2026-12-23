# Permissions and Safety Controls

Reflect can read files, edit code, and run shell commands. The permission system controls what the agent is allowed to do.

---

## Permission Pipeline

When the model requests a tool, the permission engine evaluates in this
order (the hard floor — governance, never-allow, and destructive commands —
survives every mode, including `YOLO`):

1. **Dry-run** — Denies every tool call
2. **Governance ceiling** — Administrator policy deny always wins
3. **Never-allow** — Your personal hard ceiling; nothing overrides it
4. **PreToolUse hooks** — Can deny before autonomy
5. **Spec workflow guard** — Restricts tools until implementation is approved
6. **Destructive-command hard floor** — Always denied
7. **Explicit remembered rules** — One primary rule store (deny wins over allow since the P0-1 collapse); checked before autonomy
8. **Autonomy mode + classifiers** — Determines whether an otherwise-unruled call prompts
9. **User prompt / high-risk approval gate** — Optional second confirmation for network/destructive actions

Legacy session rules and persisted exact rules are migrated into the one
primary rule store read-once and then frozen as separate decision inputs;
session-rule writes keep flowing into that store.

---

## Autonomy Tiers

There are three modes (the `Ctrl+L` cycle, the tier picker, and the status
bar all show exactly these):

| Mode | Behavior |
|------|----------|
| `manual` | Prompt for every tool call |
| `semi-auto` | Safe reads/writes and read-only-shaped commands auto-approve; risky actions ask first. **The default for new installs** |
| `yolo` | No normal prompts; governance, never-allow, hooks, explicit rules, spec gates, destructive-command blocking, and high-risk approval still apply |

Retired names still work as aliases and migrate onto these modes:
`always_ask`/`scout`/`basic` → `manual`, `builder`/`operator`/`full` →
`semi-auto`, `autonomous` → `yolo`. Persisted legacy tier numbers migrate
the same way on load (Basic→Manual, Full→Semi-auto), never loosening.

Set with:

```
/permission mode semi-auto
```

`/autonomy` is an older name of `/permission` and works the same way.

In `semi-auto`, Reflect writes files without asking only inside the folder of
the session. For a link, the place it leads to counts.

### Commands that always need you

Some shell commands run more than their text shows: `$(…)` and backticks,
`<(…)`, `eval`, `exec`, a pipe into a shell such as `curl … | sh`, and `sudo`.
They run only after you have approved the command itself, once or with "always"
for this exact call. A rule such as `Bash(git:*)` doesn't cover them, and in
`yolo` and in headless runs they are refused. The model is told what to do
instead.

Destructive commands and commands that open files with credentials don't run
even if you approve them.

---

## Rule Matching

### Bash Rules

```bash
# Prefix matching
Bash(git *) — matches `git status`, `git commit`, etc.

# Glob matching
Bash(git * main) — matches `git checkout main`
```

A rule that forbids something is checked against each command of a line, so
`Bash(git push*)` also stops `cd app && git push`. It holds for every tool that
runs a command: Bash, PowerShell, Git, Jobs, Monitor and the terminal tools.

### Path Rules

```toml
# Edit rules
Edit(src/**/*.go) — matches Go files under src/
Read(/Users/**/secrets/*) — matches secrets anywhere
```

A `Write` or `Edit` rule with a pattern that forbids something holds for every
tool that changes files, such as MultiEdit, Patch and Refactor. A link counts as
the file it leads to.

### MCP Rules

```toml
MCPTool(linear__*) — matches all tools from linear server
```

---

## Administrator Policy

An administrator can limit what Reflect may do on a computer. Nothing in a
session, in the settings or in a project can allow what this policy forbids. It
is a JSON file that only the administrator should be able to change:

| System | File |
|--------|------|
| Linux | `/etc/reflect/security_policy.json` |
| macOS | `/Library/Application Support/Reflect/security_policy.json` |

```json
{
  "version": 1,
  "capabilities": [
    { "scope": "bash", "action": "deny", "pattern": "git push*", "reason": "use the merge queue" },
    { "scope": "network", "action": "deny", "pattern": "https://internal.example.com/*" }
  ],
  "denied_tools": ["Download"],
  "sensitive_paths": ["/srv/keys/*", "~/.ssh/*"]
}
```

| Field | Meaning |
|-------|---------|
| `capabilities` | Rows that `deny` or `allow` a scope: `bash`, `filesystem_read`, `filesystem_write`, `filesystem_delete`, `network`, `secrets`, `spec`, `mcp` or `code_intel`. Without a `pattern` a row is for every call. A `deny` always wins. |
| `denied_tools` | Tools that can't be used. `MCPTool` stands for all tools of MCP servers. |
| `denied_bash` | Patterns of commands that can't be run. |
| `sensitive_paths` | Files that no tool may use, whether a tool names them or a command does. |
| `fail_closed` | With `true`, everything that no row allows is denied. |

Reflect refuses every tool call while the file exists but can't be read, or has
an action or scope it doesn't know. Check a policy before you install it:

```bash
reflect governance validate policy.json
reflect governance explain Bash "cd app && git push" --path policy.json
reflect governance show                      # the policy in effect
```

A policy judges what a call says. It can't know which files a program opens by
itself, what a variable or a pattern such as `*` stands for in a command, or
what a command typed into a terminal piece by piece will be. Use a
[sandbox](18-execution-and-permissions.md) or the permissions of the operating
system where that matters.

---

## Enforcement Layers

Permissions control what the model can request; tool-level guards enforce the
hard limits:

| Layer | Controls |
|-------|----------|
| Rules | Tool access |
| Hooks | Pre-execution blocking |
| Tool guards | Destructive-command blocking, path guard, sensitive-path protection |

Recommended combination:
- restrictive rules
- PreToolUse hooks
- explicit `--add-dir` scoping

---

## Hook-based Security

Create a `PreToolUse` hook to enforce allow lists:

```json
{
  "hooks": {
    "PreToolUse": [{
      "matcher": "Bash",
      "hooks": [{"type": "command", "command": "bin/safe-shell.sh"}]
    }]
  }
}
```

See [Hooks](10-hooks.md) for hook authoring.

---

## Classifier Auto-Approve (Opt-In, Off by Default)

For tool calls the deterministic classifiers do not already allow (safe Bash
and safe in-project writes still auto-allow first), Reflect can ask a model
— through Relay, never a provider call in Reflect itself — to approve or
deny instead of prompting you. This mode is **off by default** and requires
both switches:

```bash
# settings.json (user config only; project settings cannot enable it)
{ "classifier_auto": true }
REFLECT_CLASSIFIER_AUTO=1 reflect
```

Either switch alone leaves the mode disabled and behavior unchanged.

The model sees the whole command, or the file for other tools. A command longer
than 16 KiB is handled as if this mode was off.

| Situation | Result |
|-----------|--------|
| Classifier approves | Allowed without a prompt |
| Classifier denies | Denied (fail-closed) |
| Timeout, model error, or unparseable reply | Denied (fail-closed) |
| Dangerous pattern (`rm -rf`, force-push, prod deploy, …) | Denied unless it also matches `classifier_auto_allow_dangerous`; the classifier alone can never approve it |
| Unattended (exec/daemon/CI/cron) and classifier unavailable | Denied |
| 3 consecutive classifier denials | Loop guard trips: classifier stops being asked; interactive calls surface to you, unattended calls deny |

Dangerous-pattern exceptions need an explicit allowlist entry in settings,
for example:

```json
{ "classifier_auto_allow_dangerous": ["Bash(git push --force*)"] }
```

Every classifier decision is audit-logged with the tool name, a SHA-256
hash of the arguments (never the raw arguments), the verdict, the model id
Relay returned, and decision latency.

---

## Secret-Output Guardrail (Opt-In, Off by Default)

Reflect already redacts detected secrets from tool output before it
reaches the model. The secret-output guardrail is an optional,
defense-in-depth layer on top of that redaction: when enabled, a tool
result that still contains a detected secret (a token-shaped string, or
the value of a secret-named environment variable) aborts the turn with a
typed guardrail tripwire error instead of being delivered.

It is **off by default** and requires an explicit opt-in:

```bash
REFLECT_GUARDRAIL_SECRET_OUTPUT=1 reflect
```

Only the value `1` enables it; unset, empty, or any other value leaves
behavior unchanged (no guardrail is registered). The master kill switch
still wins: with `REFLECT_GUARDRAILS=off` the guardrail layer is
disabled entirely, even if `REFLECT_GUARDRAIL_SECRET_OUTPUT=1` is set.

Enable it only with the false-positive cost in mind: legitimate tool
output that contains token-shaped strings — reading a `.env` file,
example credentials in documentation, or test fixtures with fake
tokens — will abort the turn while the guardrail is on.

---

## Best Practices

1. **Use narrow patterns** — More specific rules are safer
2. **Combine layers** — Rules + hooks + tool guards
3. **Review project config** — Unknown repos may have allow rules
4. **Test policies** — Verify with `dontAsk` mode
5. **Trust model** — Require trust for project automation

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Dashboard](23-dashboard.md) | HUD and monitoring |
| [Monitoring Usage](24-monitoring-usage.md) | Telemetry |

---

© 2026 GrayCode AI. All rights reserved.
