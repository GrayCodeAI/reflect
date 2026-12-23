# Agent Mode (ACP) and IDE Integration

Reflect can run as an Agent Client Protocol (ACP) server so editors and other
clients can drive a Reflect session over stdio.

---

## What Is ACP?

The [Agent Client Protocol (ACP)](https://agentclientprotocol.com) is a standard
for communication between an AI agent and a client such as an IDE. It provides:

- **Session management** — create, load, and resume conversations
- **Prompt submission** — send messages and receive streamed responses
- **Tool visibility** — see tool usage in real time
- **Permission handling** — approve or deny tool executions through the client

---

## stdio Transport

Run Reflect as an ACP server over stdio:

```bash
reflect acp
```

stdout is the JSON-RPC channel; logs are kept off stdout. The client starts the
process and speaks ACP over stdin/stdout.

Clients include:

- [Rove](https://github.com/GrayCodeAI/rove), which finds an installed Reflect
  by itself
- IDE extensions (Zed, Neovim, Emacs)
- Custom automation tools
- ACP client libraries

New sessions start with the model, provider, permissions, and hooks of your
normal Reflect configuration. Set them with `reflect config`, `reflect models`,
or the settings file.

### Example: Zed

Register Reflect as an agent server in Zed's settings:

```json
{
  "agent_servers": {
    "reflect": {
      "command": "/absolute/path/to/reflect",
      "args": ["acp"]
    }
  }
}
```

Use an absolute path so the editor can find the binary even when it does not
inherit your shell `PATH`.

---

## Session Options

A client can change these for each session, also while Reflect is working:

| Option | Values |
|--------|--------|
| Mode | Plan, Act, or Review |
| Model | The models of your configured providers that can use tools |
| Approvals | Manual, Semi-auto, or YOLO, up to the highest level your configuration allows |

A model chosen during a turn is used from the next prompt on. It stays with the
session: when the session is opened again and the model isn't available, Reflect
says so and doesn't switch to another one. Sessions in which nobody chose a
model follow your configuration. The approval level isn't stored.

---

## What Clients Can Show

- **File changes** as diffs, before you approve an edit and after it is made
- **Usage**: how full the context is after each request to the model, and what
  the session cost. Clients see no cost when the price of a model isn't known.
- **Questions** as forms, if the client supports them. Reflect waits for the
  answer until the turn ends.
- **Sessions**: list, open, rename, close, and delete them. Reflect saves a
  session while it works, so most of a turn survives a crash.

---

## Agent Personas

Agent personas are separate from the ACP server. Manage them with:

```bash
reflect agent list
reflect agent create reviewer --description "Reviews diffs"
reflect agent show reviewer
reflect agent remove reviewer
```

A persona created this way can be selected for a normal session or referenced
from your workflow.

---

## Permissions

ACP routes tool-permission prompts back to the client through
`session/request_permission`. The client decides whether a tool call is allowed,
so an IDE can present its own approval UI. A request stays open until it is
answered or the turn ends.

---

## Troubleshooting

- **No output / client disconnects** — make sure nothing else is writing to
  stdout. Diagnostics and logs belong on stderr.
- **Command not found** — use the absolute path to the `reflect` binary in the
  client configuration.
- **Provider errors** — run `reflect doctor` in the same environment to check
  credentials and model configuration.

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Headless Mode](14-headless-mode.md) | Non-interactive `reflect -p` and `reflect exec` |
| [Hooks](10-hooks.md) | Lifecycle commands |
| [MCP Servers](07-mcp-servers.md) | External tool servers |

---

© 2026 GrayCode AI. All rights reserved.
