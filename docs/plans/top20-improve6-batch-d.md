# Top20 improve6 batch D: rune-safe truncations, quota-history bound, secret-output guardrail

Base: `main` @ 343e8051. Branch: `feat/improve6-batch-d`.
Source: `/tmp/opencode/top20-audit7.md` candidates 5, 6, 7.

## Item 1 — Rune-boundary-safe truncations (config)

Evidence: audit7 candidate 5. Byte-budget cuts in `internal/config`
could split a multi-byte rune and put invalid UTF-8 into the prompt:
the hierarchy formatter mid-block cut (`hierarchy.go`, budget
`block[:remaining]`), the per-file hierarchy cap
(`content[:MaxHierarchyFileBytes]`), the standalone instruction total
cap (`instructions.go`, `Content[:n-excess]`), and the unified budget's
three truncate closures (startup, cross-agent, rules:
`Content[:keep]`). A grep of the same package found three sibling
cuts of the same class, snapped identically for consistency:
`readInstructionFile`'s per-file cap, the cross-agent per-file cap in
`config.go`, and the context-reference expansion cap in
`context_refs.go`.

Design:

- One helper in `internal/config`:
  `truncateToUTF8Boundary(s string, n int) string`. It never expands
  beyond `n`: when `n < len(s)` and the first excluded byte `s[n]` is
  a UTF-8 continuation byte, the cut backs off to the start of that
  rune (at most 3 bytes for valid UTF-8). `n <= 0` yields `""`;
  `n >= len(s)` yields `s` unchanged. ASCII and on-boundary cuts are
  byte-identical to today.
- Applied at every site above. Budgets remain byte budgets; output
  never exceeds them and may deliver up to 3 fewer bytes per cut file.
- Delivered-byte accounting stays exact by construction: every
  reported count is taken from the post-snap string.
  - Hierarchy formatter: `DeliveredBytes = len(snapped)` (session
    budget settlement in `internal/tool` consumes this number).
  - Hierarchy per-file warning: reports `len(snappedPrefix)`, the
    bytes actually emitted before the truncation marker.
  - Cross-agent records: unified truncate closure sets
    `Injected = len(snapped)`; the per-file cap path already derives
    `Injected` from the final `Content`.
  - Standalone/unified total caps: inspectors report `len(Content)`,
    which is the snapped length; the shed loop still terminates the
    truncation at the boundary file (total may land up to 3 bytes
    under the cap, which is within budget).

## Item 2 — Quota-history growth bound (engine)

Evidence: audit7 candidate 6. `appendQuotaHistoryLocked`
(`internal/engine/usage_limits.go`) appends on every persisting-prune
bucket expiry with no size check; only the reader caps its result
(`MaxQuotaHistoryLimit` = 500), while `ReadQuotaHistory` scans the
whole file on every call.

Design:

- Retention cap in lines: `QuotaHistoryRetainedRecords = 10_000`
  valid records. Justification: 20x headroom over the reader maximum
  (`MaxQuotaHistoryLimit` = 500, itself 10x the 50-record default), so
  no reader-visible history is lost — compaction only ever discards
  records no reader could return — while the file stays bounded to
  roughly 10k short JSON lines (on the order of 1–2 MiB at typical
  record sizes). This cap is the retention product choice the audit
  asked to be signed off explicitly; it is a named constant, not a
  scattered literal.
- Trigger: tail-compaction runs only from the persisting prune path,
  inside `appendQuotaHistoryLocked` after the new records are appended
  and the file is closed (the append happens under the `QuotaStore`
  lock from `pruneExpiredLocked`, called by `Record`/`saveLocked`).
  It never runs on a read: `ReadQuotaHistory` is a separate path and
  the in-memory read rotation in `Counter` does not call the
  persisting prune. The reader parser is unchanged.
- Rewrite: `compactQuotaHistoryFile(path, keep)` streams the file
  once (reusing the reader's bounded line reader and
  `validQuotaHistoryRecord` predicate), keeps a ring of the last
  `keep` valid raw lines, and — only when the valid count exceeds
  `keep` — writes them to a temp file in the same directory (0600),
  then renames over the original. A concurrent reader keeps the old
  inode. Blank, malformed, oversize, and structurally invalid lines
  are dropped on rewrite; when no rewrite is needed the file is left
  byte-identical.
- Failure is non-fatal: any compaction error (temp creation, write,
  rename) skips compaction, leaves the just-appended records in
  place, and warns once per store (`historyCompactWarned`, guarded by
  the store lock that serializes the prune path). `Record` never
  fails because of compaction.

## Item 3 — Secret-output guardrail, env opt-in (engine)

Evidence: audit7 candidate 7. The guardrail chain is wired
(construction in `ToolService`, tool scope and output scope in
`ExecuteOne`) but has zero production registrants. The cheap safe
pattern set already exists in `safety.OutputRedactor`
(`internal/engine/safety/output_redactor.go`, `IsClean`).

Design:

- New env `REFLECT_GUARDRAIL_SECRET_OUTPUT=1` (trimmed, exactly `1`,
  following the repo's other opt-in env gates). Default OFF: unset or
  any other value registers nothing and the chain stays the empty
  pass-through it is today. This is explicitly not default-on — the
  output redactor already neutralizes model-bound output, so this
  guardrail is defense-in-depth abort semantics, and false positives
  (legitimate `.env`/fixture reads containing token-shaped strings)
  abort the turn when enabled.
- When enabled, `newGuardrailChainFromEnv()` (used by both
  `NewToolService` and the lazy `Guardrails()` materialization)
  registers one output-scope guardrail named `secret-output` whose
  check builds on a per-service `safety.OutputRedactor` with
  `RegisterEnvSecrets()` applied at construction. `!IsClean(ev.Output)`
  trips a typed `guardrail.TripwireError` with a generic reason that
  never embeds the secret or the output text; existing chain semantics
  abort the turn.
- `REFLECT_GUARDRAILS=off` remains the master kill switch: a disabled
  chain registers nothing and passes every scope, even with the
  secret-output env set.

## Tests

- Rune safety at every site (helper unit cases plus integration at
  the formatter, per-file hierarchy cap, standalone total cap, all
  three unified closures, per-file instruction cap, cross-agent
  per-file cap, and context-reference cap) with astral/CJK fixtures
  landing mid-rune: `utf8.ValidString`, length ≤ cap, and exact
  post-snap accounting (formatter `DeliveredBytes`, hierarchy
  warning bytes, cross-agent `Injected`).
- Quota compaction: keeps last N valid lines, corrupt lines dropped
  on rewrite, no rewrite at/under N, read paths (`ReadQuotaHistory`,
  `Counter`) never compact, compaction failure tolerated (append
  still succeeds, original file intact), and a store-level rotation
  past 10,000 records bounds the file.
- Guardrail: off by default (empty chain), env on trips on a secret
  in tool output (typed tripwire via the chain and via tool
  execution) and on a known env secret value, clean output passes,
  master-off overrides.

## Out of scope

- Hierarchy resume offsets (still L-class per audit7).
- Changing quota retention values or adding a retention setting.
- Default-enabling the secret-output guardrail (product decision).
- Reader-side behavior changes for quota history.

## Verification

- `go build ./...` — pass.
- `go test ./internal/config/ ./internal/tool/ ./internal/engine/ -run 'Hierarch|Instruction|Quota|Guardrail' -count=1`
  — pass (config, tool, engine all ok).
- `go test ./internal/config/ ./internal/tool/ ./internal/engine/ -count=1`
  (full touched packages, beyond the targeted pattern) — pass.
- `go vet ./internal/config/ ./internal/engine/ ./internal/tool/` — pass.
- `gofmt` clean on touched files; `git diff --check` clean.
