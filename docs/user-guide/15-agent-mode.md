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

- IDE extensions (Zed, Neovim, Emacs)
- Custom automation tools
- ACP client libraries

The model, provider, permissions, and hooks come from your normal Reflect
configuration. Select them before starting the server, for example with
`reflect config`, `reflect models`, or the corresponding settings file.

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
so an IDE can present its own approval UI.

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
