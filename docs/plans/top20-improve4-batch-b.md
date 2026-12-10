# Top20 improve4 batch B: historical classifier-audit readback + `/rewind [checkpoint]`

Base: `main` @ c99bc5a4. Branch: `feat/improve4-batch-b`.
Source: `/tmp/opencode/top20-audit5.md` candidates 4 and 5.

## Item 1 — Historical classifier-decision readback (`/autonomy audit history`)

Evidence: improve2 batch C persists every classifier decision to the
tamper-evident security log (`Session.recordClassifierDecision`,
`internal/engine/classifier_audit.go:65-73`; hash-only detail
`verdict=… reason=… model=… latency=… args_hash=…` from
`formatClassifierDecisionDetail` :79-85, tool in `Event.Tool`), but
`/autonomy audit` renders only the in-memory ring
(`PermissionService.AuditLog()`, `permission_service.go:1539`) via
`cmd/permissions_center.go:758`. Pre-restart decisions were invisible
in the TUI (reachable only unfiltered via `reflect securitylog show`).

Design:

- Pure parser in `internal/engine/classifier_audit.go` inverting
  `formatClassifierDecisionDetail` field-by-field (`verdict`, `reason`,
  `model`, `latency`, `args_hash`, in order; `-` model maps back to
  empty; latency must parse). Any deviation → entry skipped.
- `ClassifierDecisionHistoryFromEvents(events, n)` filters
  `Type == "classifier_decision"` (foreign entries skipped), attaches
  `Time`/`Tool`/`Seq` from the `securitylog.Event`, and bounds the
  result to the most recent `n` entries in chronological order
  (matching `classifierAuditLog.Format`/`Recent` conventions in
  `internal/engine/safety/classifier_auto.go`). Default/max bounds are
  named constants (50 / 500).
- `Session.ClassifierAuditHistory(n)` reads the session's own security
  log directory (`s.sec.dir`, falling back to
  `securitylog.DefaultDir()` — the same resolution `securityLog.record`
  uses), so temp-dir sessions in tests and the default dir in
  production share one path. `securitylog.Entries` on an absent log
  returns `(nil, nil)`, which renders as a clear empty message.
- `Session.ClassifierAuditHistoryText(n)` renders header + one line
  per entry in the ring's field order, with a full date+time (history
  spans restarts/days, unlike the ring's time-of-day).
- TUI: `/autonomy audit history [N]` in `cmd/permissions_center.go`
  (parts[2] checked before plain `audit` text is used). Plain
  `/autonomy audit` output is unchanged. Invalid N is a usage error.
  Hash-only: records carry `args_hash` only, never raw args.
  Read-only: no log writes, ring untouched.

## Item 2 — `/rewind [checkpoint]`

Evidence: `ListCheckpoints`/`RewindTo` (`internal/session/rewind.go:22,51`)
operate on the durable `session.Session.Messages` shape and have zero
production callers; the live engine session is `engine.Session` over
`[]types.RelayMessage` (`RawMessages()`), so routing through
`RewindTo` would bypass the journal/persistence service. Existing
`/rewind` (`cmd/chat_commands_session.go:399-411`) only undid the last
exchange via `features/session.RemoveLastExchanges` + `LoadMessages`.

Design (adapted to the real API, per brief):

- New RawMessages-native helper in `internal/features/session/rewind.go`
  mirroring `session/rewind.go:30-44` boundary rules on
  `[]types.RelayMessage`: user-without-tool-results and
  assistant-text-without-tool-use. Text for preview falls back to
  joined `ContentParts`. `Checkpoint{Ordinal, Index, Role, Preview}`:
  `Ordinal` is the user-facing id printed by the list, `Index` is the
  raw-message position truncation uses.
- `TruncateToCheckpoint(messages, cp)` returns `messages[:cp.Index+1]`
  (inclusive, like `session.RewindTo`) after dropping any trailing
  dangling fragment (assistant tool-use without results, or tool
  results with no matching preceding call), so tool pairs can never
  be left half-open by a checkpoint built from a malformed history.
  Callers apply the result via the established `session.LoadMessages`
  path (same as old `/rewind` and `/drop`).
- TUI wiring in `handleSessionCommand` case `/rewind`:
  - no arg → list checkpoints (behavior change from old
    undo-last-exchange; old capability preserved as `/rewind last`);
  - `/rewind <ordinal>` → validate, refuse while `m.waiting`
    (`/drop` parity), `m.saveSession()` FIRST (persist-first, the
    `/clone` pattern, so the pre-rewind transcript is durable before
    truncation), then a pending-confirmation prompt;
  - `/rewind last` → old last-exchange removal, same confirmation;
  - anything else / out of range → usage error, no mutation.
- Confirmation is TUI-native, mirroring the YOLO pending-confirm
  (`pendingYOLOConfirm`, `cmd/chat_submit.go:31`): a new
  `pendingRewind` field on `chatModel` consumes the next submitted
  input; only `parseConfirm` positives (`y`/`yes`, the
  `confirmDestructive` vocabulary in `cmd/ui.go:43`) execute, anything
  else cancels with the conversation unchanged. (`confirmDestructive`
  itself is a blocking terminal prompt for CLI commands and cannot be
  used inside the bubbletea update loop.)
- On confirm: re-derive checkpoints from live `RawMessages()` (stale
  targets error instead of truncating blindly), truncate +
  `LoadMessages`, trim display messages by the Hydrate display-count
  of the removed raw tail (the `/drop` heuristic class, skipping
  transient system notices and never the welcome entry), invalidate
  viewport cache, report removed count.
- Help/catalog/tips/user-guide updated from "undo last exchange" to
  the list/select forms.

## Out of scope

- No change to plain `/autonomy audit`, the in-memory ring, or the
  security-log write path/format (parser is pinned to the formatter
  by round-trip tests).
- No journal/DAG forking semantics (`/fork` owns that); rewind is an
  in-place truncation through `LoadMessages`, like `/drop`.
- `internal/session.ListCheckpoints/RewindTo` unchanged (durable-store
  shape; still zero prod callers, now documented as superseded for
  the live TUI path by the features/session helper).

## Tests

- Engine: parser round-trip vs `formatClassifierDecisionDetail`,
  foreign-type and malformed-detail entries skipped, bound (default +
  explicit + max), absent log → empty, `ClassifierAuditHistoryText`
  rendering, no raw secret.
- features/session: checkpoint boundaries from RawMessages (tool
  turns skipped), truncation preserves tool-pair invariants incl.
  dangling-fragment cleanup, invalid checkpoint errors, list format.
- Cmd: `/autonomy audit history` renders + empty state; `/rewind`
  list, select+confirm truncates raw+display, cancel leaves
  conversation unchanged, invalid index usage error.

## Results

- `go build ./...` passes; `gofmt -l` clean on touched trees.
- `go test ./internal/engine/ -run Classifier -count=1` passes
  (parser round-trip incl. empty-model `-`, malformed-detail table,
  foreign-type skip, default-50/max-500 bounds, absent-log empty,
  security-log round-trip with no raw secret).
- `go test ./internal/features/session/ ./internal/features/commands/`
  passes (checkpoint boundaries from RawMessages incl. ContentParts
  previews, truncation preserves tool pairs for every checkpoint,
  dangling-fragment cleanup, arg parsing, display counts).
- `go test ./cmd/ -run 'TestRewind|TestAutonomyAudit'` passes
  (list/select/persist-first/confirm/cancel/invalid/already-at/
  `last`/waiting-guard; audit-history render after simulated
  restart with plain ring audit unchanged, bounded + invalid-N,
  absent-log empty).
- Full suites: `go test ./cmd/ -count=1` passes (162s);
  `go test ./internal/engine/ -count=1` passes;
  `go test ./internal/session/ -run Checkpoint|Rewind` passes
  (durable-shape helpers untouched).
