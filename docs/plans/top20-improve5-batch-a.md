# Top20 improve5 batch A: oteltrace ended events + hierarchy budget peek

Base: `main` @ 11831857. Branch: `feat/improve5-batch-a`.
Source: `/tmp/opencode/top20-audit6.md` candidates 1 and 5.

## Item 1 — Complete oteltrace host-event emission

### Evidence (at base)

- Content-free constructors exist with zero production callers:
  `oteltrace.ToolEndedEvent` (`host_events.go:185`), `TurnEndedEvent`
  (`:196`), `ApprovalEvent` (`:203`), `CompactionEvent` (`:208`).
- `spans.go:17` emits `turn.start` with `sessionID=""`;
  `StartToolSpan` emits `tool.start`; `EndSpanWithError` emits only a
  generic `error` event on failure. Successful ends, durations, and
  statuses never reach the env-gated JSONL emitter.
- Tool spans bypass `EndSpanWithError` entirely:
  `internal/engine/tool_service.go:681` (finishDenied),
  `:722` (guardrail trip), `:1260` (CompleteResult) call `span.Finish()`.
- Decision choke points exist at `tool_service.go:747`
  (permission `recordPolicy`) and `:785` (approval `recordPolicy`);
  compaction converges at `context_compaction.go:182`
  (`recordCompaction`).

### Decision

- `EndSpanWithError` remains the single ended-event path:
  - On `err != nil` it keeps the existing behaviour exactly (redacted
    `error.message` span tag + generic `error` host event carrying only
    `CategorizeError`, never message text) so
    `TestEndSpanWithErrorEmitsKindOnly` still passes unmodified.
  - It then finishes the span and, when the default emitter is enabled,
    emits the ended event derived from the span: `tool.*` →
    `ToolEndedEvent(tool.name tag, tool.id tag, Duration(), status,
    errorKind)`; `agent_loop` → `TurnEndedEvent(session.id tag,
    Duration(), prompt/completion token tags, status)`; any other span
    (`session`, test spans) emits nothing, preserving prior behaviour.
  - Status derivation: `err` → `error`/`canceled`/`timeout` from
    `CategorizeError`; no err but `error=true` tag (post-process flipped
    a result to failure) → `error`; otherwise `ok`. Duration comes from
    the finished span. No args, content, or error text ever enters a
    host event (constructors have no such fields).
  - Disabled (Noop) emitter: the ended-event branch is skipped
    wholesale and span finishing is unchanged — zero behaviour change.
  - Nil span is a no-op (defensive; existing callers already guard).
- `StartAgentLoopSpan` gains a `sessionID` parameter (mirroring
  `TurnStartedEvent(sessionID, ...)` and `StartSessionSpan`): it tags
  `session.id` and emits `turn.start` with the real id. The single
  production caller (`stream.go:549`) passes `s.SessionID()`
  (persist id, `""` only before one is assigned). At the turn-end
  site the stream loop tags `prompt_tokens`/`completion_tokens` from
  its final usage so `turn.end` carries the counts.
- The three tool-service `Finish()` sites switch to
  `EndSpanWithError`: finishDenied (semantic tag first, error from the
  denial message — the host event carries only the categorical kind),
  guardrail trip (typed `tripErr`), and `CompleteResult` (`result.err`,
  which may be nil when post-processing flipped the result; the
  `error=true` tag set there drives the `error` status).
- `ApprovalEvent(toolName, allow|deny)` at both decision sites:
  unconditionally after the permission check (`:747`, before the deny
  return), and at the approval gate (`:785`) inside the existing
  `ApprovalEnabled()` condition (independent of `recordPolicy` wiring,
  preserving its exact gating). Tool name + decision only.
- `CompactionEvent(strategy)` from `recordCompaction` (after the
  empty-strategy guard): strategy name only, never summary text.

### Tests (oteltrace + engine)

- Tool ended: `tool.start` then `tool.end` with tool name/call id,
  `status=ok`, duration > 0 (backdated start), no arg/secret leakage.
- Turn ended: `turn.start`/`turn.end` carry the real session id;
  error path yields `status=error` + `error_kind=other` with no error
  text, and the legacy generic `error` event still fires.
- Approval: engine execution (allow via YOLO, deny via dry-run) emits
  `approval` events with decision only and matching `tool.end`.
- Compaction: `recordCompaction` emits `compaction` with strategy
  only; a secret carried in the compaction summary never appears.
- Disabled emitter: Noop default → spans still finish, nothing emitted,
  tool results unchanged.

## Item 2 — Hierarchy session-budget Remaining peek + /context surfacing

### Evidence (at base)

- `ToolService` tracks `hierarchyDeliveredBytes`
  (`tool_service.go:81`), computes remaining internally (`:117`), and
  resolves the budget (`:170`), but exposes none of it.
  `internal/tool/hierarchy.go:92` collects candidates (re-reading
  instruction files per accessed path) before claiming, so once the
  256 KiB session budget (`config/hierarchy.go:45`) is spent every
  later tool result still pays full collection cost and then has every
  claim refused — silently.
- `/context` (`cmd/chat_subcommand_context.go`) renders only the
  startup inventory; session-budget usage is invisible.

### Decision

- Optional interface on the claimer seam, in `internal/tool`:
  `HierarchyBudgetPeeker` with
  `HierarchyBudgetStatus() (deliveredBytes, budgetBytes, remainingBytes, deliveredFiles int)`.
  It is asserted via type assertion, so `HierarchyClaimer`'s
  Claim/Settle signatures are untouched and existing fakes/impls are
  unaffected. `remaining = budget − delivered − reserved` (clamped
  ≥ 0, exactly the claim arithmetic); `deliveredFiles` is the count of
  files marked delivered this session (`len(hierarchySeen)` — stub
  partials below the threshold count bytes but not files).
- `ToolService.HierarchyBudgetStatus` implements it under
  `hierarchyMu` (read-only; resolves the budget once, as claims do).
- `appendHierarchyInstructionsForPaths` peeks before collection: a
  wired claimer implementing the peeker with `remaining <= 0` returns
  the tool result untouched, skipping candidate collection (the wasted
  per-path probes) — claims would refuse anyway. Nil claimer, or a
  claimer without the peeker (tests/direct calls), proceeds exactly as
  before. Skip fires only at 0 remaining.
- `/context` appends one line when a session's tool service is
  available:
  `hierarchy session budget: <delivered> / <budget> bytes used (<n> files delivered)`.
  No session/tools/peeker → no line (existing bare-model tests
  unchanged). The 256 KiB constant is untouched.

### Tests

- Peek accuracy (engine): delivered/budget/remaining/seen exact across
  claim-in-flight (reserved reduces remaining, not delivered),
  full settle, partial settle, and exhaustion.
- Exhausted skip (tool): an exhausted peeker claimer never sees a
  `Claim` call and no hierarchy text is appended; a peeker with
  remaining budget delivers normally; the existing non-peeker fake
  still works (unchanged suite).
- `/context` (cmd): wired session with delivered bytes renders the
  exact budget line in both bare and `show` forms.

## Out of scope

- Tuning the 256 KiB session-budget constant (product sign-off;
  env override already exists).
- Cached-token attribution on `turn.end` (the constructor has no
  cached-tokens parameter; prompt/completion counts are tagged from
  the stream's final usage at the turn-end site).
- Fixing `StartSessionSpan`'s timestamp-as-session-id tag at
  `stream.go:209` (not a host-event surface).
- Orphaned `oteltrace.SessionTrace` duplicate (audit6 below-the-cut).
