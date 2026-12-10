# Top20 improve7 batch B — hunkreview shadow retention + shared file-audit handle

Base: `main` @ a9523df4. Source audit: `/tmp/opencode/top20-audit8.md`
candidates 3 (hunkreview shadow copies accumulate forever) and 4
(file-audit handle per ToolService). Branch `feat/improve7-batch-b`.

## Item 1 — Hunkreview shadow-copy retention (safe half now)

### Evidence (re-verified at base)

- Zero `RemoveAll` under `internal/hunkreview` (grep): nothing ever deletes
  shadow copies. Shadow root is `<StateDir>/shadow/<sessionID>`
  (`hunkreview.go:117`), per-turn `turn-N/baseline|after` (`:292-302`).
- Caps (10 MiB/file, 256 MiB/turn, `:44-45`) bound one turn only;
  `bytesCopied` resets every `BeginTurn` (`:246`), and `BeginTurn`
  (`:234-266`) resets only in-memory maps — prior `turn-*` dirs persist for
  the life of the process/session dir.
- Hosts calling `EnableHunkTracking` at startup (`cmd/options.go:429` via
  `newConfiguredReflectSessionFactory`) mint `session-<unixnano>` trackers
  (`hunkreview.go:109`, `internal/engine/tool_service.go:269`). The daemon
  factory (`cmd/daemon.go:362-380`) uses that same path, and the daemon
  creates a fresh engine session per request (`internal/daemon/daemon.go:941`),
  so one orphan `session-<nano>` shadow dir per daemon request.

### Decision: per-turn wipe at `BeginTurn` (this process, this tracker)

`BeginTurn` runs before any tool of the new turn executes, and every reader
(picker/ship/restore: `cmd/chat_subcommand_hunks.go`, `RestoreBaseline`
`hunkreview.go:894`, `Hunks`) only ever reads the *current* turn. Wiping
prior turn dirs at turn rollover therefore needs no retention product
decision.

Ownership rule (the only dirs deleted):

1. Candidate set is derived from this tracker's own counter: turns
   `1..turn-1` are exactly the turns this tracker instance began in this
   process. A reattached tracker (new object/process, same sessionID)
   starts at turn 0 → `BeginTurn` → turn 1 has no candidates, so dirs from
   a previous process are *not* touched by this rule.
2. Each candidate path must be exactly
   `<shadowRoot>/turn-<n>` (known naming; containment-checked against the
   cleaned `shadowRoot`, never outside it) and must `Lstat` as a real
   directory (symlinks are skipped, never followed).
3. If `<candidate>/manifest.json` exists it must parse and match
   `session_id == tracker.SessionID` and `turn == n`; a mismatch (foreign
   or other-session dir) is skipped. A missing manifest is accepted only
   under rule 1 (this tracker created the dir via `MkdirAll` in
   `saveManifestLocked`/`copyCapped`; manifest save is best-effort and is
   the one step that can have failed).
4. Deletion happens under `t.mu` in the same critical section that
   increments the turn, so no concurrent hook can be writing a prior-turn
   dir mid-wipe. Failures are soft (best-effort cleanup must never fail a
   turn) and simply leave the dir for a later turn/cross-session prune.

### Decision: daemon per-request orphan cleanup (conditional, implemented)

Lifecycle check: the daemon session is request-scoped. It is registered
live only for the generation (`registerLiveSession`/`unregisterLiveSession`,
`daemon.go:1064-1065`), persisted to the session store (conversation, not
shadow) before/at stream end, and discarded when the handler returns; the
next request for the same sessionID builds a *new* session with a *new*
`session-<nano>` tracker (daemon factory never reattaches by sessionID).
Only the parentsession's own synchronous tool hooks write its tracker
(subsessions get fresh ToolServices with no tracker —
`subSession`, `session.go:503`), and `TurnManager` schedules deliver
synchronously (`ResumeTurnSchedules`, `session.go:1434`). So at handler
return the `session-<nano>` shadow dir is provably dead for the factory
path — *with one caveat*: an SSE disconnect can return from the handler
while the generation goroutine is still unwinding. That race is closed by
making cleanup terminal (below), not by hoping the goroutine finished.

Implementation:

- `Tracker.Close()` (new): terminal. Sets `closed` under `t.mu` first;
  all later hook entry points (`BeginTurn`, `BeforeMutate`,
  `AfterMutate`, `SnapshotAfterTool`, `RecordToolResult` baseline write,
  `SaveManifest`) become no-ops, so a racing goroutine cannot recreate
  the tree after removal. Hook copies already in flight hold `t.mu` and
  finish before `Close` proceeds.
- `Close` removes the *whole session* shadow root only if ownership
  verifies for every entry: root base name == `sessionID` (path-element
  safe), and every entry is a non-symlink `turn-<n>` dir passing the
  manifest/counter rule above with `n <= t.turn`. Any unverifiable entry
  aborts the whole removal (nothing deleted). Empty/missing root → nil.
- Daemon: `defer` registered immediately after successful `newSession`
  in `handleChat` (so every early return cleans up, and LIFO ordering
  runs it after `genCancel`, live-session unregistration, and stream
  consumption, but still under the session stripe lock). It calls
  `Close` **only** when the tracker ID matches the ephemeral
  `session-<digits>` shape minted by `NewTracker("")`; named-session
  trackers (possible via custom factories / TUI reattach semantics) are
  never auto-deleted by the daemon.

### Explicitly not doing (follow-up, needs retention sign-off)

Cross-session / cross-process prune of sibling `shadow/*` dirs (age- or
count-based) at `NewTracker`/`EnableHunkTracking`. An over-short retention
could delete a resumable session's reattachable shadow (TUI reattach by
sessionID, `chat_subcommand_hunks.go:28-32`), so the retention constant is
a product choice. Per-turn wipe bounds growth *within* a live session to
one turn; daemon cleanup bounds daemon growth to zero per request;
interactive CLI sessions still leave ≤1 turn-dir per sessionID per
process, plus abandoned-tracker dirs when a host swaps trackers
mid-session (e.g. `/new`). A named retention const + generous default is
the follow-up.

## Item 2 — Shared process-wide file AuditLog handle

### Evidence (re-verified at base)

- No `Session`/`ToolService` `Close` exists (grep), so there is no
  lifecycle hook for the per-service handle. `ensureFileAuditLog`
  (`tool_service.go:564-586`) opens one `tool.AuditLog` per ToolService;
  the daemon mints a ToolService per request, so fds accumulate until GC.
- `AuditLog.Close` has no production callers; `OpenAuditLog` has exactly
  one production caller (the shared-open site). Day-rollover is already
  centralized in the handle (`AuditLog.Record` → `rotateLocked`,
  `audit.go:57-93`), so one long-lived handle rotates correctly.

### Decision: one shared handle cached in the engine package

- Package-level shared state in `internal/engine` (`tool_service.go`):
  `sharedFileAuditMu sync.Mutex`, `sharedFileAuditLog *tool.AuditLog`,
  `sharedFileAuditTried bool`. Per-service fields
  (`fileAuditMu/fileAuditLog/fileAuditTried`) are removed.
- Gate order in `ensureFileAuditLog` (load-bearing):
  1. nil receiver → nil.
  2. Per-service `fileAuditDisabled` (evaluation isolation,
     `session.go:391`) → nil. Checked *first*, so a shared handle opened
     by a non-eval service can never leak into an eval session, and eval
     services never trigger the open (no `<StateDir>/audit` creation).
  3. `REFLECT_AUDIT_LOG=off` spellings → nil, checked on every call via
     new exported `tool.FileAuditEnabled()` (wrapper over the existing
     unexported predicate; `tool.OpenAuditLog` semantics unchanged for
     direct callers/tests). Checked before the shared cache is consulted,
     so toggling the env off mid-process still yields nil.
  4. Only then the process-wide once-open: first non-gated caller opens
     via `tool.OpenAuditLog()`; failure warns once and is sticky
     (`tried`) for the process, mirroring the old per-service tried-once.
- The cache lives in the engine, **not** in `tool.OpenAuditLog`, so tool
  package tests that open/close their own handles keep isolated semantics.
- Process exit closes the fd implicitly (documented on the shared vars);
  no `Close` lifecycle is invented. Day-rollover needs no action
  (`Record` rotates).
- Consequence/known limitation: the shared handle binds to the state dir
  resolved at first open. Production state dir is fixed per process;
  engine tests that switch `REFLECT_STATE_DIR` reset the shared state via
  an in-package test helper (close + clear), registered with
  `t.Cleanup` so no fd leaks across tests. Also updates the stale
  multi-handle comment in `AuditLog.Record`: engine writers now share one
  mutex (process-global); direct `OpenAuditLog` callers can still hold a
  second handle, and the single-`Write` discipline still protects lines.

## Tests

- hunkreview: multi-turn tracker — turn-1 baseline present after
  `BeginTurn` #1, gone after `BeginTurn` #2, turn-2 intact; foreign
  `turn-N` dir with another session's manifest untouched; sentinel file
  outside the shadow root untouched; `Close` removes an owned ephemeral
  session root (all manifests valid) and aborts (deletes nothing) when an
  unverifiable entry is present; hooks after `Close` recreate nothing.
- engine: two ToolServices return the same pointer; shared handle opened
  by a normal service does not leak into an eval session (nil, no audit
  dir in caller or trial state); `REFLECT_AUDIT_LOG=off` still nil after
  the shared handle is open; existing `file_audit_test.go` suites adapted
  (reset helper + identity assertions).
- daemon: factory with `session-<digits>` tracker → shadow dir gone after
  the chat request completes; named-session tracker → dir retained.

## Verification

```bash
go build ./...
go test ./internal/hunkreview/ ./internal/engine/ ./internal/tool/ -run 'Hunk|Audit'
gofmt -l internal/hunkreview internal/engine internal/daemon internal/tool cmd
```
