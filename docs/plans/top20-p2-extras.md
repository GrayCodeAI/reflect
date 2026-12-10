# Top20 P2 extras — low-risk batch (G15/G27/G28/G35/G38/G39/G43)

Source: `reports/Top harness features for Reflect.md` (P2 table) and
`research_notes/Top harness features for Reflect/reflect_audit.md`.
Branch: `feat/top20-p2-extras`. Concepts only — no competitor code copied.

Constraints applied to every item: Go zero-CGO, env-gated or additive-only
(zero default behaviour change), small focused commits, unit tests per item.

## Status summary

| Item | Status | Notes |
| --- | --- | --- |
| G27 LSP formatter-after-edit | Implemented | `REFLECT_LSP_FORMAT_ON_EDIT` (default off); bounded, failure non-fatal |
| G35 Watch-files `AI!`/`AI?` | Implemented (already shipped) + tightened | `--watch` loop already existed; `AI?` prompt now answer-only |
| G38 NDJSON/print contract | Implemented | `reflect exec --output ndjson` (alias `--output-format ndjson`) |
| G39 Recipe YAML (simplified) | Implemented | `reflect exec --recipe file.yaml "prompt"`; strict minimal schema |
| G15 `/tasks` background rows | Implemented | Structured tasks unchanged; background agent/shell rows appended |
| G28 Hooks typed-chain | Implemented (small ergonomics) | `OnBeforeTool`/`OnAfterTool`/`OnToolFailure` typed registrars |
| G43 Session Spaces (local) | Implemented (minimal) | `Space` label on sessions + picker filter/display; `exec --space` |

## Deferred (explicitly out of scope)

PTY panel (G37/L), plugin signing/provenance (G49), published contracts
module extraction, Homebrew tap, localization framework, ACP v2 migration,
pure-Go CodeMatch replacement. Reasons per report P2 table gate column.

## G27 — LSP formatter-after-edit (`internal/lsp/format.go`)

- `REFLECT_LSP_FORMAT_ON_EDIT=1|true|yes|on` enables; anything else (incl.
  unset) is off — default behaviour byte-identical.
- After a successful `Write`/`Edit`/`MultiEdit`, if the file extension maps
  to a configured LSP server, Reflect transient-opens the file
  (`ExecuteTransient`: didOpen → `textDocument/formatting` → didClose),
  applies returned `TextEdit`s, and rewrites the file only when they change
  it. Unknown extensions are a silent no-op.
- Bounded: 15 s context timeout in the tool hook; source bounded by the
  existing 10 MiB transient limit. Failure is non-fatal: the write still
  succeeds and the tool result carries a warning note.
- LSP character offsets are treated as rune offsets (exact for ASCII/BMP
  text); out-of-range edits are rejected rather than applied.

## G35 — Watch-files `AI!`/`AI?` comments

Already shipped in this tree (verified): `--watch` flag (default off),
`cmd/ai_comments.go` scanner + `runWatch` fsnotify/polling loop in
`cmd/chat_print.go`, token stripping after successful dispatch.
This batch tightens `formatDirectivePrompt`: `AI?` is now answer-only
("do not edit any files"); `AI!` acts now. Enforcement is prompt-level —
threading a hard read-only autonomy into the print path would be invasive
and is deferred (see batch notes).

## G38 — NDJSON contract (`reflect exec --output ndjson`)

One JSON object per line on stdout; stable schema version 1:

```json
{"type":"session_start","seq":1,"time":"...","session_id":"...","model":"..."}
{"type":"message_delta","seq":2,"time":"...","session_id":"...","content":"..."}
{"type":"thinking","seq":3,"time":"...","session_id":"...","content":"..."}
{"type":"tool_start","seq":4,"time":"...","session_id":"...","tool":"Bash","tool_id":"..."}
{"type":"tool_end","seq":5,"time":"...","session_id":"...","tool":"Bash","tool_id":"...","content":"..."}
{"type":"usage","seq":6,"time":"...","session_id":"...","usage":{"prompt_tokens":10,"completion_tokens":5}}
{"type":"message_final","seq":7,"time":"...","session_id":"...","content":"<full response>"}
{"type":"error","seq":8,"time":"...","session_id":"...","error":"..."}
{"type":"done","seq":9,"time":"...","session_id":"...","result":{...ExecResult...}}
```

`seq` is monotonic from 1 per run. `done` is always the last line and
carries the same `ExecResult` shape as `--output-format json`. Rejected
with `--fanout` (fan-out has its own comparison report).
Existing `text`/`json`/`stream-json` formats are unchanged.

## G39 — Recipe YAML (simplified)

Minimal versioned schema, strictly validated (unknown fields rejected):

```yaml
version: 1            # required, must be 1
name: my-recipe       # required
instructions: |       # required
  Do the thing.
mcp_servers:          # optional, merged into settings for this run
  - name: fs
    command: npx
    args: ["-y", "@modelcontextprotocol/server-filesystem", "."]
skills: [code-review] # optional, skill names only (no paths)
params:               # optional
  model: <model-id>   # pass-through name only; Relay owns providers
  max_turns: 20
  max_budget_usd: 1.50
```

Precedence: `--agent` model > `--model` > recipe `params.model`;
`--max-turns` > recipe `params.max_turns`; recipe budget applies when no
budget is configured. The run prompt is
`instructions + skills + user prompt`. `--recipe` is rejected with
`--fanout`. No provider/protocol fields beyond the model name pass-through.

## G15 — `/tasks` background rows

`/tasks` previously listed only structured session tasks. It now also
appends simple background rows (name/id, kind, status, duration) from the
process-wide `taskruntime` registry, sorted by start time. When no
background tasks exist the output is unchanged. `Task*` tools and the
parallel-agent grid already existed and are untouched.

## G28 — Hooks typed-chain formalization

The ~21 canonical events + vendor aliases + `FnV2` envelope hooks already
existed. This batch adds only ergonomic typed registrars in
`internal/hooks/typed.go`: `OnBeforeTool`, `OnAfterTool`, `OnToolFailure`
(and package-level equivalents on the global registry), delivering a
typed `ToolEvent{Tool, Args, Output, IsErr, Path, Envelope}` decoded from
the standard payload keys. No new events, no dispatch changes.

## G43 — Session Spaces (local named groups)

Additive `space` label (`Session.Space`, `Entry.Space`, omitempty) shown
in the session picker as `[space]` and matched by picker search
(`space:name` exact-group filter, plus plain substring scoring). Assigned
per run with `reflect exec --space <name>` (resumed sessions keep their
existing space unless `--space` overrides) or via
`features/session.SetSpace`. Empty space = today's behaviour everywhere.
Local grouping only; hosted sharing remains the existing bring-your-own
seam (unchanged).
