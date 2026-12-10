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
/autonomy tier semi-auto
```

---

## Rule Matching

### Bash Rules

```bash
# Prefix matching
Bash(git *) — matches `git status`, `git commit`, etc.

# Glob matching
Bash(git * main) — matches `git checkout main`
```

### Path Rules

```toml
# Edit rules
Edit(src/**/*.go) — matches Go files under src/
Read(/Users/**/secrets/*) — matches secrets anywhere
```

### MCP Rules

```toml
MCPTool(linear__*) — matches all tools from linear server
```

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
