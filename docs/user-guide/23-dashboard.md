# Dashboard and HUD

The Reflect TUI exposes system status through a few slash commands and CLI
subcommands.

---

## Opening Status Views

In the TUI:

```text
/ecosystem         # Ecosystem status (Relay and token pipeline)
/path              # Developer path readiness
/doctor            # Run diagnostics: build, tests, lint
/status            # Session id, model, mode, tools, cost
```

From the shell:

```bash
reflect path       # Developer path readiness
reflect doctor     # Full health report
```

---

## Ecosystem Status

`/ecosystem` shows the status of the components Reflect depends on:

| Component | Meaning |
|-----------|---------|
| Relay (providers) | Provider runtime ready / error |
| Token pipeline | Context and token accounting available |
| Memory | Local memory subsystem ready |

---

## Developer Path

`reflect path` (or `/path`) verifies readiness to chat:

- Configuration setup
- Credential status
- Security readiness

`reflect doctor` runs deeper checks and reports build, test, and lint health.

---

## Usage Display

View credit usage and cost:

```text
/usage
```

`/usage` is an alias for `/cost`. It shows token consumption, estimated cost,
and a per-model breakdown for the current session.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Monitoring Usage](24-monitoring-usage.md) | Telemetry and usage details |

---

© 2026 GrayCode AI. All rights reserved.
