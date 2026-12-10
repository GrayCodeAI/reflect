# Top20 improve8 batch C: tool host-event SessionID + evalloop ATIF token splits

Base: `main` @ ce300c72. Branch: `feat/improve8-batch-c`.
Source: `/tmp/opencode/top20-audit9.md` candidates 5 and 6.

## Item 1 — Tool host events carry SessionID (audit9 candidate 5)

### Evidence (at base)

- `StartToolSpan` (`internal/observability/oteltrace/spans.go:29-35`) tags
  only `tool.name`/`tool.id` and emits `ToolStartedEvent(toolName, toolID, nil)`
  with no session id; `emitEndedSpanEvent` (`spans.go:86-91`) emits
  `ToolEndedEvent` with no session id. The error path in
  `EndSpanWithError` already reads `span.Tags["session.id"]` (`spans.go:69`)
  — always `""` for `tool.*` spans, since only agent-loop/session spans set
  that tag (`spans.go:20,43`). Turn events are correctly attributed, so a
  consumer joining the opt-in JSONL stream by `session_id` sees every
  turn.start/turn.end but no tool.start/tool.end/error attribution.

### Parentage verification (traced before fixing)

`Tracer.StartSpan` stores the created span in ctx (`trace.go:86`,
`spanKey` at `:159`, `SpanFromContext` at `:162`).

Production stream path — parent present:

- `internal/engine/stream.go:552`:
  `ctx, loopSpan = oteltrace.StartAgentLoopSpan(ctx, ..., s.SessionID(), ...)`
  — the returned ctx carries the agent-loop span, tagged `session.id`.
- The same iteration ctx flows to tool execution:
  `stream.go:1076` `s.Tools().ExecuteAll(ctx, toolCalls, ...)` →
  `internal/engine/tool_service.go:718,729` `ExecuteOne(ctx, ...)` →
  `tool_service.go:784` `oteltrace.StartToolSpan(ctx, ...)`.
  Note `EndSpanWithError(loopSpan, nil)` at `stream.go:895` runs *before*
  `ExecuteAll` in the current flow, but the span pointer and its `Tags`
  map persist in ctx, so copying `session.id` from it still works.
- `executeSingleToolWithTool` (`stream_tool_exec.go:236,255`) also forwards
  its ctx to `ExecuteOne`; when called from the stream loop the parent is
  the same agent-loop span.

Paths without a parent in ctx — tag stays absent (documented, no regression):

- Direct `ExecuteOne`/`ExecuteAll`/`executeSingleTool` calls with
  `context.Background()` (engine tests and host code that bypasses
  `Stream`), e.g. `RunUserShellCommandResult` callers passing a background
  ctx (`cmd/chat_subcommand_shell.go:19`), and the legacy
  `ExecuteRegistered` compatibility wrapper (`tool_service.go:1414-1415`)
  when its caller passes a span-less ctx.
- `ToolService` has no session-id field, so ctx is the only channel;
  absent parent ⇒ `session.id` tag unset ⇒ `SessionID` empty ⇒ omitted on
  the wire via `omitempty`, exactly as unattributed events behave today.

### Exporter allowlist verification

There is no tag allowlist left to update: the old `span_exporter.go`
allowlist was deleted in improve7-D (that file is absent at base). The
JSONL emitter marshals the `HostEvent` struct directly
(`host_events.go:103-121`) and `SessionID` is already a field
(`json:"session_id,omitempty"`, `:41`) — the same field turn events
serialize today, exercised by existing turn.start/turn.end tests. In-memory
`Span.Tags` are serialized unfiltered (`trace.go:24`). The underlying OTel
SDK span never receives `SetTag` attributes for any tag (pre-existing for
agent-loop/session spans too), so copying `session.id` onto the tool span
puts it on exactly the same footing as the existing spans.

### Fix

In `StartToolSpan` (`spans.go`), before `t.StartSpan` overwrites the ctx
value, look up the parent via `SpanFromContext(ctx)` and, when it carries a
non-empty `session.id` tag, copy it onto the tool span and set it on the
emitted `tool.start` event. In `emitEndedSpanEvent`, set the same tag value
on the `tool.end` event (the error event already reads the tag in
`EndSpanWithError`, so it is fixed by the tag copy alone).

The constructors `ToolStartedEvent`/`ToolEndedEvent` keep their signatures:
the only production caller is `spans.go` itself, and setting `SessionID`
on the constructed event mirrors the existing `ErrorEvent` pattern at
`spans.go:68-70`. No wire change for existing consumers beyond populating
the already-present `session_id` field.

### Tests

- oteltrace: session/agent-loop parent → tool span in its ctx → assert
  `tool.start`, `tool.end` (ok and error paths) and the legacy `error`
  event carry `session_id`, and the tool span's `session.id` tag is set.
- oteltrace: ctx without a parent span → tool events unchanged and
  unattributed (no `session_id` key on the wire).
- Engine: a streamed turn whose client issues a tool call emits
  tool.start/tool.end with the session's real persist id (prod parentage
  path above); direct `ExecuteAll` on a background ctx stays unattributed.

## Item 2 — Evalloop ATIF token splits (audit9 candidate 6)

### Evidence (at base, verified types)

- The cost snapshot type is `cost.Snapshot`
  (`internal/engine/cost/cost.go:20-27`): `PromptTokens`, `CompletionTokens`,
  `CacheReadTokens`, `CacheWriteTokens`, `TotalCostUSD`. (There is no
  `internal/features/evalloop/cost.go` at base.)
- `SessionRuntime.Run` sums the splits away:
  `result.TokensUsed = usage.PromptTokens + usage.CompletionTokens`
  (`internal/features/evalloop/session.go:149`), where
  `usage := sess.CostValue().Snapshot()` (`:144`).
- `trialTrajectory` receives only the combined count and records it as
  agent extra with a comment admitting the loss (`trial.go:257-261`,
  `"reflect_tokens_used_total"`).
- `atif.ConvertOptions` already carries `PromptTokens`/`CompletionTokens`/
  `CachedTokens`/`CostUSD` pointers (`internal/atif/convert.go:18-21`)
  wired into `FinalMetrics` (`:156-162`), but no production caller sets the
  token pointers — `cmd/eval_atif.go:137-140` sets only `CostUSD` (its
  `--session` path has no persisted split source; see Out of scope).

### ATIF v1.8 schema check

Pinned version is ATIF-v1.8 (`internal/atif/atif.go:23`). `FinalMetrics`
(`atif.go:58-65`) has `total_prompt_tokens`, `total_completion_tokens`,
`total_cached_tokens`, `total_cost_usd`, `total_steps` — all `omitempty`
pointers. There is **no cache-write field** in v1.8 `FinalMetrics` (nor in
per-step `Metrics`, `atif.go:107-113`). Validator rule (`validate.go:134-136`):
`cached_tokens` must be a subset of `prompt_tokens` when both are set.

Cache mapping decided accordingly:

- Cache *read* → `TotalCachedTokens` when > 0 and consistent with the
  prompt total (prompt unset, or cached ≤ prompt). If cached > prompt
  (possible when a provider reports cache reads disjoint from its prompt
  count), the pointer is *not* set — instead the value is kept explicitly
  in agent extra as `reflect_cached_tokens`, so the export still validates
  and no data is lost.
- Cache *write* → agent extra `reflect_cache_write_tokens` when > 0
  (no ATIF field exists).

Known snapshot limitation (documented, not changed here): the cost
snapshot's cache counters are only fed by `Cost.AddCacheTokens`
(`cost.go:75`), which has no production caller at base —
`recordStreamUsage` (`stream_usage.go:91`) calls only `AddForModel`.
So in current prod trials `CachedTokens`/`CacheWriteTokens` will read 0
until that feeding gap is closed separately; the threading below is
snapshot-faithful and sets the cache pointers whenever the snapshot
carries them. Prompt/completion splits are populated on every trial.

### Threading path

1. `evalloop.Result` (runtime.go) gains additive split fields:
   `PromptTokens`, `CompletionTokens`, `CachedTokens` (cache read),
   `CacheWriteTokens`, populated from the same `Snapshot` at
   `session.go:149`. `TokensUsed` keeps its prompt+completion semantics
   for compatibility.
2. `evalloop.Trial` (trial.go) gains the same split fields (persisted in
   `result.json`, `omitempty`), copied from `Result` in `RunTrial`.
3. `trialTrajectory` receives the splits (private func, signature change
   is free) and populates `ConvertOptions.PromptTokens` /
   `CompletionTokens` / `CachedTokens` pointers when > 0 (with the cache
   subset guard above), and agent `Extra`: `reflect_tokens_used_total`
   (combined, unchanged for backward compatibility), plus
   `reflect_cache_write_tokens` when > 0, plus `reflect_cached_tokens`
   only in the cached>prompt fallback case.
4. `atif.FromMessages` already lands the pointers in
   `FinalMetrics` (`convert.go:156-162`); no ATIF package change needed.

### Tests

- Scripted trial integration: `RunTrial` with a usage-bearing scripted
  client → `trajectory.json` parses via `atif.Parse` (validator passes),
  `FinalMetrics.TotalPromptTokens`/`TotalCompletionTokens` match the
  scripted usage exactly, `reflect_tokens_used_total` extra still present
  and equals prompt+completion. `Result`/`Trial` split fields match too.
- `trialTrajectory` unit test with explicit splits including cache read
  (≤ prompt) → `TotalCachedTokens` set; cache write → extra only;
  cached > prompt → pointer withheld, value in extra, validator passes;
  zero splits → pointers absent, combined extra unchanged.

## Out of scope

- Persisting split token totals in session meta for the
  `cmd/eval_atif --session` path (audit9 below-the-cut: needs an additive
  persisted-fields decision; null splits there stay honest).
- Feeding `Cost.AddCacheTokens` from `recordStreamUsage` (cache cost
  accounting: prompt-token semantics vs Anthropic-style disjoint cache
  counts need a pricing decision; separate gap).
- Any emitter gating, OTel SDK attribute export, or wire-format change
  beyond populating existing fields.
