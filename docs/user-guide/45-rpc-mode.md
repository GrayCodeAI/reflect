# RPC Mode

`reflect rpc` runs Reflect as a long-lived server controlled by JSON
records over stdin/stdout (Pi-style). Use it to embed the agent in
another process — a desktop app, an IDE plugin, a test harness — without
parsing the TUI.

```bash
reflect rpc
```

stdout carries protocol records only; diagnostics go to stderr. Close
stdin or send SIGINT/SIGTERM for an orderly shutdown.

---

## Commands

Requests are newline-delimited JSON. `id` is echoed on the response.

### `prompt`

```json
{"id": 1, "type": "prompt", "message": "Review the diff", "cwd": "/path/to/repo"}
```

`message` and `cwd` may also arrive inside `params`. A `prompt` first
returns an immediate started response:

```json
{"id": 1, "type": "response", "command": "prompt", "success": true, "data": {"disposition": "started", "cwd": "/path/to/repo"}}
```

Then the run streams events (below) and ends with `agent_settled`.
Prompts expand `/template` invocations before the session sees them.

### `get_state`

```json
{"id": 2, "type": "get_state"}
```

```json
{"id": 2, "type": "response", "command": "get_state", "success": true, "data": {"server": "reflect", "version": "1.3.1"}}
```

### `ping`

```json
{"id": 3, "type": "ping"}
```

```json
{"id": 3, "type": "response", "command": "ping", "success": true, "data": {"pong": true}}
```

Unknown commands return `success: false` with `unknown command: <type>`.

---

## Events

| `type` | Payload |
|--------|---------|
| `message_update` | `data.delta` — streamed assistant text |
| `thinking_update` | `data.delta` — streamed thinking text |
| `tool_call` | `data.id`, `data.name` |
| `tool_result` | `data.id`, `data.name`, `data.content`, `data.is_error` |
| `usage` | `data.prompt_tokens`, `data.completion_tokens`, `data.cache_read_tokens`, `data.cache_write_tokens` |
| `agent_error` | `error.message` |
| `agent_settled` | `data.session_id` — emitted once per prompt |

---

## Sessions

One session is kept per server process (per `cwd`): prompts append to it,
so conversation context survives across prompts. Switching `cwd`
rebuilds the session (firing `session_end` for the previous one).
Shutdown closes the session, firing `session_end` lifecycle hooks.

Dispatch is sequential: a prompt's full event stream completes before
the next command is read, so responses never interleave on stdout.
