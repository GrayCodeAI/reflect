# RPC Mode

Run `reflect rpc` to embed Reflect in an editor or desktop app. Send one
JSON object per line on stdin. Read stdout continuously for replies and
events. Diagnostics go to stderr.

## Start a prompt

Give each request an `id` so your client can match the response even if
other commands return first.

```json
{"id":1,"type":"prompt","message":"Review the diff","cwd":"/path/to/repo"}
```

You can also put `message` and `cwd` in `params`. Prompts expand
`/template` invocations before the session sees them. When work starts,
Reflect returns a fresh `data.run_id` for this execution.

```json
{"id":1,"type":"response","command":"prompt","success":true,"data":{"disposition":"started","cwd":"/path/to/repo","run_id":"6b66879c-d670-496f-8f29-d598694ae116"}}
```

Keep that run ID. Streamed events carry it at the top level. A successful
start acknowledges dispatch. Wait for `agent_settled` to learn the outcome.

## Check progress

Send these commands at any time, including while the model is working.

```json
{"id":2,"type":"ping"}
{"id":3,"type":"get_state"}
```

```json
{"id":2,"type":"response","command":"ping","success":true,"data":{"pong":true}}
{"id":3,"type":"response","command":"get_state","success":true,"data":{"server":"reflect","version":"0.0.2","active":{"prompt_id":1,"run_id":"6b66879c-d670-496f-8f29-d598694ae116","cancelling":false},"queued":[]}}
```

`active` is `null` when idle. `queued` lists waiting runs in dispatch order.
Each entry includes your original request ID as `prompt_id`, the server's
`run_id` and the cancellation state. This response omits prompt text.

## Cancel one run

Use the exact `run_id` from the start response or `get_state`. A delayed
request carrying an old run ID cannot cancel another prompt, even when the
client reuses a request ID.

```json
{"id":4,"type":"cancel","params":{"run_id":"6b66879c-d670-496f-8f29-d598694ae116"}}
```

For an active run, the first response acknowledges the cancellation request.
Keep reading events while the engine stops and cleans up. The final event
confirms the cancellation.

```json
{"id":4,"type":"response","command":"cancel","success":true,"data":{"disposition":"cancelling","run_id":"6b66879c-d670-496f-8f29-d598694ae116"}}
{"type":"agent_settled","run_id":"6b66879c-d670-496f-8f29-d598694ae116","data":{"session_id":"example","status":"cancelled","stop_reason":"cancelled"}}
```

- For a queued run, `cancel` returns `disposition: cancelled`. The original
  prompt receives `success: false` and `error.code: cancelled`. It never
  starts and has no settlement event.
- Missing targets return `invalid_target`. Stale or unknown targets return
  `unknown_run`. Other work continues.
- A cancellation can take time during setup or cleanup. Completed edits
  and external effects can remain. Review the checkout before retrying.

## Interpret events

| Event | Payload |
| --- | --- |
| `message_update` | `data.delta` contains assistant text |
| `thinking_update` | `data.delta` contains streamed thinking text |
| `tool_call` | `data.id` and `data.name` identify the tool |
| `tool_result` | `data.id`, `data.name`, `data.content` and `data.is_error` |
| `usage` | Prompt, completion, cache read and cache write token counts |
| `agent_error` | `error.message` describes the failure |
| `agent_settled` | `data.status`, `data.session_id` and, when available, `data.stop_reason` |

Every started prompt emits one settlement while the connection stays open.
A session ID can be empty if startup failed. Use the status to decide what
to show the user.

| Status | Meaning |
| --- | --- |
| `completed` | The turn reached a normal end. Review any tool results and test evidence independently. |
| `cancelled` | The request was interrupted. |
| `failed` | Setup or streaming reported an error. |
| `incomplete` | The engine stopped early or supplied no normal end. Inspect the stop reason for a limit, refusal, timeout or failed checks. |

## Sessions and shutdown

Prompts run one at a time. A waiting prompt receives its start response
when it reaches the front. Reflect buffers up to 16 waiting prompts and
8 MiB total across their IDs, messages and working directories. Excess
prompts return `success: false` with `error.code: queue_full`. Control replies
can arrive between any two streaming events. Match replies by `id` and
events by `run_id`.

The same working directory keeps the conversation across prompts, including
after cancellation. Changing `cwd` closes the previous session and starts
another. Closing stdin drains accepted prompts before shutdown. SIGINT or
SIGTERM requests shutdown and drops queued work. If output delivery fails,
Reflect stops dispatching work. A lost connection can leave the last outcome
unknown. Check for existing changes before resubmitting.
