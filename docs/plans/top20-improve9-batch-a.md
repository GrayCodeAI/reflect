# Top20 improve9 batch A: cache/thinking counters + `reflect cost` repoint

Base: `main` @ 7ead65f0. Branch: `feat/improve9-batch-a`.
Source: `/tmp/opencode/top20-audit10.md` candidates 1 and 2.

## Item 1 — Feed cache/thinking counters (counters-only, no charge change)

### Evidence (at base, verified)

- Relay semantics (pinned `relay@v1.0.0`, `llm/types.go:221-235`):
  `PromptTokens` is the TOTAL input count and already includes
  `CacheReadTokens` + `CacheCreationTokens`; `CompletionTokens` includes
  `ThinkingTokens` where the provider bills reasoning as output. RelayUsage
  fields: `PromptTokens`, `CompletionTokens`, `TotalTokens`,
  `CacheCreationTokens`, `CacheReadTokens`, `ThinkingTokens` — reflect aliases
  it as `types.RelayUsage` (`internal/types/client.go:57`).
- `Cost.AddCacheTokens` (`internal/engine/cost/cost.go:75`) is the only writer
  of the snapshot cache counters and has **zero production callers** (grep:
  definition + `cost_extra_test.go:74` only). Worse, it *charges* cache tokens
  again (read ×0.1, write ×1.25 of input price) on top of the full-price
  prompt charge in `addLocked` (`cost.go:68-73`, which prices `PromptTokens`
  as-is) — calling it from `recordStreamUsage` would double-charge.
- `recordStreamUsage` (`internal/engine/stream_usage.go:79-122`) already
  receives the splits (guards on cache fields at `:84`, forwards them into
  `StreamEvent.Usage` at `:169-170`) but calls only `AddForModel` and appends
  a `usage.Record` omitting cache/thinking. `ThinkingTokens` had zero
  references in reflect prod.
- improve8-C threaded ATIF cache splits from the cost snapshot
  (`evalloop/session.go:144-153` → `Trial` → `trialTrajectory`), so once the
  snapshot counters are fed, ATIF `total_cached_tokens` / cache-write extra
  populate with no evalloop change.
- `usage.Record` already has additive `json:",omitempty"` fields
  `CacheReadTokens`/`CacheWriteTokens`/`ReasoningTokens`
  (`internal/usage/ledger.go:31-33`); schema version stays 1 (same precedent
  as the attribution fields at `:37-39`). The only prod writer of the ledger
  is `recordStreamUsage`.

### Design (counters-only proof)

- `Cost.RecordCacheTokens(read, write int)` and
  `Cost.RecordThinkingTokens(n int)`: increment counters under the mutex,
  **never touch `TotalCostUSD`**. Negative provider values are clamped out
  (ignored per-field) so a malformed split cannot decrement counters.
- `Cost`/`Snapshot` gain `ThinkingTokens` (additive); `Summary()` appends a
  thinking clause only when > 0 (existing no-cache/no-thinking output
  byte-identical).
- `recordStreamUsage` calls both right after `AddForModel`, feeding
  `CacheReadTokens`, `CacheCreationTokens` (→ cache-write, same mapping the
  stream event already uses at `:170`), and `ThinkingTokens` from the
  `providerUsage` (`lastUsage`) it already receives. Cost proof: `addLocked`
  prices `PromptTokens`/`CompletionTokens` exactly as before; the new calls
  do not write `TotalCostUSD`. Test asserts same usage ⇒ same cost delta
  with and without cache/thinking fields, cache fields > 0.
- Ledger append gains `CacheReadTokens: providerUsage.CacheReadTokens`,
  `CacheWriteTokens: providerUsage.CacheCreationTokens`,
  `ReasoningTokens: providerUsage.ThinkingTokens`, plus additive
  `SessionID: s.SessionID()` (persist id; empty before assignment — see
  Item 2). Schema version unchanged.
- `usage.Summarize` total-token formula drops the cache/thinking addends
  (`TotalTokens = Input + Output`): under Relay semantics those are subsets
  of input/output, so adding them double-counts now that the fields are fed
  (they were always 0 in prod before, so no live total changes except
  removing the latent double-count). Per-model cache/reasoning aggregates
  stay as informational subset fields. `TestSummarize` expectation updated.
- Delete `Cost.AddCacheTokens` (the charging variant): zero prod callers
  (grep above), and under Relay semantics its post-hoc charge is a
  double-charge footgun. Split *pricing* (discounting the cached share of
  prompt) remains a separate maintainer decision; if adopted it belongs in
  `addLocked` pricing, not a second charge API. Its test is replaced by
  counters-only tests asserting the total is unchanged.

### Tests

- `cost`: `RecordCacheTokens`/`RecordThinkingTokens` increment counters,
  total unchanged, negatives ignored; Summary thinking clause.
- `engine` (`stream_usage_test`): cache-bearing usage → snapshot
  cache/thinking > 0, cost delta identical to the same prompt/completion
  without splits; ledger record (via `usage.Read` in a temp state dir)
  carries cache-read/write, reasoning, and session id.
- `usage`: round-trip of cache/thinking/session fields through
  `appendTo`/`ReadFrom`; Summarize subset totals.
- `evalloop`: scripted cache-bearing client → `Trial.CachedTokens`/
  `CacheWriteTokens` nonzero and ATIF `total_cached_tokens` +
  `reflect_cache_write_tokens` extra populated end-to-end.

## Item 2 — Repoint `reflect cost` at the live usage ledger

### Evidence (at base)

- `cmd/cost.go:71` reads `cost.LoadCostHistory()` (`cost.jsonl`), whose only
  writer is `CostTracker.appendToFile` (`cost_tracker.go:81`), reachable only
  via `NewCostTracker` + `LifecycleService.SetCostTracker`
  (`lifecycle_service.go:301`) + the tracker branch in `recordStreamUsage`
  (`stream_usage.go:93`) — grep-verified **zero production callers** for all
  three (tests only). `cmd/cost_test.go` seeded `cost.jsonl` by hand, hiding
  the dead writer.
- The live ledger `usage.jsonl` is appended on every `recordStreamUsage`
  (`stream_usage.go:110`) and already has a read API: `usage.Read()` /
  `usage.ReadFrom(path)` (`ledger.go:105-142`, used by `reflect usage` via
  `readUsageLedger`). No new bounded reader is needed; totals need the full
  window, so the existing full read is the right shape (the quota-history
  tail-bound pattern is for capped history listings, not totals).
- `usage.Record` fields map onto `analytics.CostEntry` (the type
  `analytics.Analyze` already consumes): Model, TaskType, InputTokens,
  OutputTokens, TotalCost → CostUSD, CreatedAtMS → Timestamp. Differences,
  honestly handled: the ledger stores no per-generation duration (→ 0,
  unused by `Analyze`) and no kept/abandoned flag (→ `Kept: true`, the dead
  branch's own stance at old `stream_usage.go:101`; yield is therefore 100%
  for completed generations — no fabricated abandoned spend). TaskType
  values are the engine's (`tool`/`code`/…), same as the dead branch fed, so
  `Analyze`'s simple/chat heuristics simply rarely fire; per-model splits the
  old output showed are preserved because the ledger is per-model.

### Fix

- `loadCostEntries` reads `readUsageLedger()` (honors the same test override
  as `reflect usage`), maps Record → `analytics.CostEntry`, then applies the
  existing `--session` (now matches the new additive `session_id`; records
  written before it existed have none and are excluded only when the filter
  is set) and `--since` filters. Command surface unchanged: `analyze` /
  `summary`, `--json`, `--session`, `--since`, output shapes, empty-state
  wording (path now points at the usage ledger).
- Delete the dead tracker cluster (grep evidence above): `cost_tracker.go`
  and its test, `LifecycleService.costTracker` field + `CostTracker()` /
  `SetCostTracker()`, and the tracker branch in `recordStreamUsage`.
- Retained, deliberately: `internal/engine/lifecycle SessionLifecycle.
  CostTracker` interface seam — a *different* type (`lifecycle.CostEntry`;
  `cost.CostTracker` never satisfied it) exercised by lifecycle tests; no
  cost.jsonl connection. Removing it is candidate-6 hygiene, out of scope
  here. `CostOptimizer` likewise stays (candidate 6).

### Tests

- `cmd` cost tests rewritten to seed through the real writer
  (`usage.Append`) instead of hand-written `cost.jsonl`: totals, session
  filter, since filter, JSON shape, empty-ledger message. One end-to-end
  case drives `usage.Append` (the writer `recordStreamUsage` uses) and
  asserts `cost summary` reports non-empty spend.

## Out of scope

- Split cache pricing in `Cost` (maintainer decision; counters only here).
- ATIF `--session` persisted splits (audit10 candidate 7; depends on the
  counters fed here but persists in session meta — separate batch).
- `CostOptimizer` / lifecycle-interface dead-code decisions (candidate 6).
- `cmd/eval_atif`, evalloop threading changes (none needed).
