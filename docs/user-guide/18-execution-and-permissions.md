# Execution & Permissions

Unless you turn on the [sandbox](#sandbox), Reflect executes agent commands
directly on the host. The safety boundary then is the permission engine plus
the tool-level guards described below.

---

## Quick Start

```bash
# Set the autonomy tier (how much Reflect may do without asking)
/autonomy tier semi-auto

# Allow or deny specific tool rules
/autonomy allow Bash(git:*)
/autonomy deny Bash(rm -rf *)

# Deny every tool call unconditionally (preview only)
/autonomy dry-run on
```

---

## Autonomy Tiers

There are three modes. `Ctrl+L` cycles through them in this order, and the
picker (`/autonomy` with no arguments) and the status bar show the same
three names.

| Mode | Behavior |
|------|----------|
| `Manual` | Prompts for permission on every tool call |
| `Semi-auto` | Safe reads, safe file changes, and read-only-shaped commands auto-approve; risky actions ask first |
| `YOLO` | Minimal prompts; only the highest-risk actions stop. Never-allow rules and destructive commands are still blocked |

`Semi-auto` is the default for new installs everywhere (session startup,
permission-center reset, and permission inspection use the same default).

The retired names (`Always Ask`, `Scout`, `Builder`, `Operator`,
`Autonomous`, and the persisted values `basic`/`full`) still load and
migrate onto the three modes — `Scout`/`Always Ask` become `Manual`,
`Builder`/`Operator` become `Semi-auto`, and `Autonomous` becomes `YOLO`.
Migration never loosens a saved choice.

Bare `/autonomy` opens a picker. See [Permissions and Safety](22-permissions-and-safety.md)
for the full model.

---

## Tool-Level Guards

Independent of the autonomy tier, Reflect always enforces:

- **Destructive-command blocking** — patterns like `rm -rf /` are hard-blocked
  in Bash and PowerShell.
- **Path guard** — file tools are restricted to the working directory and any
  directories added with `--add-dir` / `/add-dir`.
- **Sensitive-path protection** — credential files (`~/.ssh/*`, provider state,
  Reflect env files) are blocked for Read/Edit/Write.
- **Environment scrubbing** — provider API keys are removed from child-process
  environments.

---

## Sandbox

The sandbox runs shell commands of the agent apart from the rest of the
computer. It is off by default. Turn it on in the global `settings.json`
([where it is](05-configuration.md#settings-file)), or with `REFLECT_SANDBOX` and
`REFLECT_SANDBOX_PRESET`:

```json
{
  "sandbox": "os",
  "sandbox_preset": "workspace-write"
}
```

| `sandbox` | Uses |
|-----------|------|
| `os` | what the system has: Bubblewrap on Linux, `sandbox-exec` on macOS |
| `bwrap`, `seatbelt` | that one |
| `docker`, `microsandbox` | a container or a small virtual machine; `REFLECT_SANDBOX_IMAGE` chooses the image |
| `off` | nothing |

`sandbox_preset` is `read-only`, `workspace-write` or `full`. If the chosen
sandbox isn't available, commands are refused rather than run without it.
`/sandbox` shows what is on and what the computer offers. File tools, MCP
servers and hooks don't run in it.

---

## Dry-Run Kill Switch

`/autonomy dry-run on` denies every tool call unconditionally, regardless of
tier or spec stage. Useful for CI/headless previews.

---

## Folder Trust

`/trust add`, or `reflect trust add` in a shell, lets the automation of a
project run: its hooks, plugins, skills, prompts and language servers. In other
folders they don't load. A worktree is as trusted as its repository.

When a project has such automation and you haven't trusted its folder:

| Started as | What happens |
|---|---|
| `reflect` | It asks at the start, and runs without the automation if you say no |
| Rove or another editor (`reflect acp`) | The session opens without it, and a notice names what is off |
| `reflect exec` | It runs without it, and names what is off on standard error |
| `reflect -p`, `--repl`, `--watch` | It doesn't start, because the hooks may be there to guard the project |

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Permissions and Safety](22-permissions-and-safety.md) | The full permission model |
| [Sessions](17-sessions.md) | Session persistence |

---

© 2026 GrayCode AI. All rights reserved.