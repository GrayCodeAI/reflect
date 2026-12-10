# Top20 improve5 batch B: quota-history reader CLI + daemon cap-drop notice

Base: `main` @ 11831857. Branch: `feat/improve5-batch-b`.
Source: `/tmp/opencode/top20-audit6.md` candidates 2 and 7.

## Item 1 — Quota-history reader CLI (`reflect quota history`)

Evidence: expired quota buckets are archived to `<quota>-history.jsonl`
(`internal/engine/usage_limits.go`, `quotaHistoryRecord` scope/key/
bucket_start/tokens/cost/requests/alerts_fired, append in
`appendQuotaHistoryLocked`) but the writer comment says the file is
"never read back" and there is no production reader or quota CLI
(`cmd/usage.go` summarizes the separate usage ledger).

Design:

- Export the record shape as `engine.QuotaHistoryRecord` (the internal
  `quotaHistoryRecord` name remains as a type alias so writer code and
  existing tests are unchanged), plus `BucketStartTime()` (Unix-nanos →
  UTC `time.Time`) and `DefaultQuotaHistoryPath()`
  (`DefaultQuotaPath() + "-history.jsonl"`).
- `engine.ReadQuotaHistory(path string, limit int)`: streaming line
  reader (bounded result via a keep-last-N ring, bounded per-line
  buffer — oversize lines are drained and skipped). Blank lines,
  malformed JSON, and structurally invalid records (scope not
  `project`/`agent`, empty key, non-positive `bucket_start`, negative
  tokens/cost/requests) are skipped, mirroring the classifier-audit
  parser discipline (improve4-b). `alerts_fired: null`/absent
  normalizes to an empty (non-nil) slice. A missing file (or empty
  path) is empty history, not an error — `nil, nil`. Limit bounds
  mirror classifier audit: `limit <= 0` → default 50, `> 500` → 500
  (`DefaultQuotaHistoryLimit`/`MaxQuotaHistoryLimit`). File order
  (append/chronological archive order) is preserved; reads never
  write, rotate, or prune the quota file.
- CLI in new `cmd/quota.go` following `cmd/usage.go`/`securitylog_cmd.go`
  patterns: parent `reflect quota` with `history` subcommand,
  `--json` and `--limit N` (flag default = engine default, engine
  caps it). Default path is `engine.DefaultQuotaHistoryPath()`; a
  package-level override variable exists for tests (the `usageLedger`
  pattern). Human output is a table: bucket start (UTC, RFC3339),
  scope, key (truncated at 30 runes), tokens, cost_usd, requests,
  alerts fired (`-` when none). Empty/missing history prints a clear
  "No quota history recorded yet." message plus the history path and
  exits 0. `--json` emits the parsed records as a JSON array
  (`[]` when empty, never `null`), in the same field shape as the
  history file.
- Read-only surface only: no quota reset/write/prune verbs (out of
  scope). The writer's "never read back" comment is updated.

## Item 2 — Daemon cap-drop notification

Evidence: producers queue follow-up/enqueue prompts with
`202 {"follow_up_queued":true}` (`internal/daemon/daemon.go`
`handleQueuedMessage`), but `streamWithQueuedTurns` drops everything
past `maxQueuedTurnsPerRequest` (8) with only a `slog.Warn`. The chat
client never learns prompts queued in good faith were discarded.

Design:

- Notice event shape: one `engine.StreamEvent{Type: "notice",
  Content: "queued-prompt cap reached: dropped N queued prompt(s)
  (per-request cap 8)", DroppedQueuedPrompts: N}` emitted ctx-aware
  (same `select` on `out`/`ctx.Done()` as the stream-failure path)
  immediately before returning at the cap. `N` counts every dropped
  prompt: the non-empty remainder of the current drained batch plus
  any prompts that arrived in the follow-up/enqueue lanes while the
  delivered turns ran (drained at cap time so the count is as-of the
  cap trip; those prompts are dropped with the session either way).
  No prompt text is ever included — count only. `engine.StreamEvent`
  gains the additive `DroppedQueuedPrompts` field (populated only for
  this notice type); its doc comment lists `notice` as a type.
- Why not `Type: "error"`: both daemon consumers turn an `error`
  event into a terminal failure (SSE ends with `event: error` and no
  `done`; buffered JSON returns HTTP 500 and discards the accumulated
  response). The 8 delivered turns succeeded, so a dropped-extra
  notice must not fail the request. `notice` is handled explicitly
  by both consumers instead:
  - SSE (`streamSSE`): writes one framed
    `event: notice\ndata: {"dropped_queued_prompts":N,"message":"…"}\n\n`
    (single-line JSON, framing intact), does not set `streamErr`,
    and the terminal `event: done` frame still follows (now carrying
    `dropped_queued_prompts` when > 0).
  - Buffered (`writeJSONResponse`): surfaces the notice in response
    metadata — additive `omitempty` fields on `ChatResponse`
    (`dropped_queued_prompts`, `notice`) — response text, 200
    status, and token/turn accounting are unchanged; under-cap
    responses are byte-identical to before (`omitempty`).
  - `api/openapi.yaml` `ChatResponse` schema gains the two optional
    properties. Clients that do not know `notice` simply ignore the
    extra SSE event / JSON keys.
- Invariants unchanged: cap stays 8 per request; exactly-once drain
  (`DrainFollowUps` + `DrainMode(QueueEnqueue)`) is untouched — the
  notice is emitted once because the cap branch returns immediately;
  under-cap completion emits no notice; legacy
  `REFLECT_QUEUE_MODES=0` returns before the drain loop and emits no
  notice (producers already reject queueing there); a cancelled
  context never resurrects a generation (existing `ctx.Err()` guard
  before each `Stream` stays, and the notice send itself is
  ctx-aware).

## Tests

- Engine parser: valid + malformed (bad JSON, blank, negative,
  missing scope, oversize line) skip, missing/empty/empty-path,
  bounded (explicit limit, default limit, >max cap), and a
  writer round-trip (seed via `QuotaStore` prune, read back).
- CLI (`cmd/quota_test.go`): human table contents, `--json` shape,
  empty/missing message, `--limit` bounding.
- Daemon (`internal/daemon/queued_drop_notice_test.go`, reusing the
  blocking echo-client harness): queue 10 prompts during the primary
  run → exactly 8 delivered, one drop notice with count 2 (buffered
  metadata + SSE `event: notice` frame, `done` preserved, no `error`
  event, dropped prompt text absent); under-cap (2 queued) → no
  notice anywhere; legacy mode → no notice and no queued delivery.
  In the cap tests 2 prompts go through the HTTP producer route
  (202 asserted) and the remaining 8 are queued with
  `Session.FollowUp` directly — the route's per-IP rate-limiter
  burst is 4, so bulk HTTP queueing would 429 for a reason unrelated
  to the cap. An idempotent release guard (deferred after
  `srv.Stop`) unblocks the echo client even if an assertion fails
  before the explicit release.

## Out of scope

- Quota mutation from the CLI (reset/prune of the live quota file).
- Producer-side per-prompt receipts beyond the existing 202, or a
  durable cross-request queue (improve4-c design boundary).
- Changing the 8/request cap or queue-mode semantics.
- TUI surfacing of quota history.

## Verification

- `go build ./...` — pass.
- `go test ./internal/engine/ ./internal/daemon/ ./cmd/ -run 'Quota|Daemon|Follow' -count=1`
  — pass (engine, daemon, cmd all ok). The new daemon tests also
  pass standalone (`-run TestDaemon_Queued`).
- `gofmt` clean on touched files.
- Manual CLI smoke with a built binary and a temp
  `REFLECT_STATE_DIR`: table output, `--json --limit 1`, missing-file
  message with exit 0, and empty `--json` (`[]`) all verified.
