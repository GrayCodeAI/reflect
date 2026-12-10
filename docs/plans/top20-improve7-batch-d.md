# Top20 improve7 batch D: orphan-duplicate deletions + shared flock helper

Base: `main` @ a9523df4. Branch: `feat/improve7-batch-d`.
Source: `/tmp/opencode/top20-audit8.md` candidates 6 (orphan duplicate
families, audit7 below-the-cut re-verified) and 8 (one shared flock helper
for the four duplicated lock sites).

This is a hygiene batch: every deletion below was re-verified caller-free
at HEAD with repo-wide greps (including `cmd/`, `sdk/`, and tests outside
the owning package) before removal, and the flock extraction preserves
per-caller lock semantics exactly (same fresh-handle acquisition, same
retained lock files, same timeout/retry constants at the callers).

## Item 1 — Orphan duplicates: evidence and verdicts

All greps are `grep -rn --include='*.go' -E '<pat>' .` at base a9523df4,
before any deletion.

| Family | Evidence (callers found) | Verdict |
| --- | --- | --- |
| (a) `oteltrace.SessionTrace` + `SessionSpan`/`SpanStatus`/`TraceSummary` (`internal/observability/oteltrace/session_trace.go`, 382 lines) | Qualified grep `oteltrace\.SessionTrace\|oteltrace\.NewSessionTrace\|oteltrace\.SessionSpan\|oteltrace\.SpanStatus\|oteltrace\.TraceSummary` → **none**. Bare `SessionTrace` hits outside the package are the *different* live type `analytics.SessionTrace` (`internal/observability/analytics.go:48`, used by `cmd/stats.go:79,109`, `internal/daemon/routes_stats_test.go`). All oteltrace hits are inside `session_trace.go` itself and its own `session_trace_test.go`. `formatDuration`/`sessionTraceExport` likewise only there. (`StartSessionSpan` in `spans.go` is a different, live API and is untouched.) | **DELETE** `session_trace.go` + `session_trace_test.go` (666 lines) |
| (b) `SafeSpanExporter` (`internal/observability/oteltrace/span_exporter.go:30-85`) | Re-verified the improve5-batch-a question at HEAD: qualified grep `oteltrace\.SafeSpanExporter\|NewSafeSpanExporter` → only the definition (`span_exporter.go:30-37`) and its own test (`host_events_test.go:67`). The exporter allowlist (`allowedSpanAttributes`, `span_exporter.go:17-24`) is referenced **only inside the orphan file itself** (`span_exporter.go:69`); a prod grep for `SpanExporter\|WithSyncer\|WithBatcher` shows the SDK path exports via OTLP (`otel_sdk.go:64-68`, `WithBatcher(traceExporter)`) and the JSONL host-event path is wired separately (`host_events.go` `JSONLEmitter` via `NewEmitterFromEnv`). The improve5 allowlist therefore never gained a production caller — wiring it would duplicate export. Only other reference was a comment at `host_events.go:70` (updated). | **DELETE** `span_exporter.go` + `TestSafeSpanExporterAllowlist` in `host_events_test.go`. Note: removing the allowlist map loses nothing live — it never guarded an export path; the live paths are OTLP (`otel_sdk.go`) and the `HostEvent`-typed JSONL emitter (content-safe by construction). |
| (c) `internal/session` rewind family (`rewind.go`: `Checkpoint`, `ListCheckpoints`, `RewindTo`, `RewindLastExchange`, `FormatCheckpointList`) | Qualified grep `session\.ListCheckpoints\|session\.RewindTo\|session\.RewindLastExchange\|session\.FormatCheckpointList\|session\.Checkpoint` → **zero callers** repo-wide incl. tests outside the package; only comments in `internal/features/session/rewind.go:14,79,187` and `rewind_test.go:25`. Live callers use the replacement family: `cmd/chat_commands_session.go:103,106,133,172` calls `sessionfeature.ListCheckpoints/FormatCheckpointList` (`internal/features/session/rewind.go:35,189`). One wrinkle: the file's unexported `truncatePreview` has a live production caller, `internal/session/diff.go:65,76` — so the file could not simply vanish. | **DELETE** the exported family + its tests in `rewind_test.go` (audit8: delete preferred for this internal, superseded family; the zero-caller condition for deletion is met — a `Deprecated:` note would only be the fallback when callers exist). `truncatePreview` **preserved** by moving it (and its two tests) into `diff.go`/`diff_test.go`, its remaining caller. Dangling comments in `internal/features/session/rewind.go`/`rewind_test.go` updated. (`CheckpointManager`/`SessionCheckpoint` in `checkpoint.go` are different, live types — untouched.) |
| (d) legacy `internal/lsp` `Client`/`ServerManager`/`Request`/`Response` (`lsp.go:16-229`) | Qualified grep `lsp\.ServerManager\|lsp\.NewServerManager\|lsp\.Client` → **none**; bare `NewServerManager()` hits only `lsp.go:55` (definition), `lsp_test.go:9`, and `lsp_extra_test.go:441+` (its own tests). Live pair confirmed: `LSPClient` (`client.go:80`) + `LSPManager` (`manager.go:46`), production callers `internal/tool/lsp.go:128,337`, `internal/tool/lsp_format_hook.go:31-39`, `internal/tool/refactor.go:777`, wired from `cmd/harness_tool_plugins.go`. (`cmd/chat_tools_lsp_test.go` `TestDefaultRegistryWiresLanguageServerManager` matches only as a substring false positive — it tests the live pair.) Shared helpers the legacy file used (`prepareCmdSysProcAttr`, `KillProcessTree`, `WaitForProcessQuiescence`) are also used by the live `client.go`/`proctree.go` and are retained. | **DELETE** `lsp.go` + whole `lsp_test.go` + the ServerManager section (80 lines) of `lsp_extra_test.go`; live `LSPClient`/`LSPManager` tests in that file retained |

Out of scope for this batch (dispatched Item 1 is families a–d only): audit8
candidate 6's same-bundle trivia `extensionconsent.DefaultEnsure/DefaultApprove`
and `AuditEntry.BackupRef` are untouched.

Post-deletion verification greps (`NewSessionTrace|SafeSpanExporter|
session.ListCheckpoints|...|ServerManager|lsp.Client`) return no `.go`
references except the `LanguageServerManager` substring false positive above.

## Item 2 — Shared flock helper (`internal/filelock`)

### Home justification

New leaf package `internal/filelock` importing only stdlib + `gofrs/flock`
(already a direct dependency, `go.mod:28`), so any caller can use it with
no import-cycle risk. Alternatives considered:

- `internal/installtxn` — rejected: its `Lock(dir)` is install-domain
  specific (fixed `.reflect-install.lock` filename, `0755`, raw
  `x/sys` unix/windows impl, no try-lock). Extending it would couple
  skillcurator/permissions to the install-transaction package.
- `internal/fsutil` — possible, but it currently has no external deps and
  holds pinned-file helpers; a dedicated `filelock` name keeps lock-guarded
  code (notably `internal/permissions`) greppable/auditable at the import.

### API

```go
// Lock: MkdirAll(parent, 0750) + fresh flock.New(path) + blocking lock.
// Returns an idempotent unlock func.
func Lock(path string) (func(), error)

// TryLockContext: same acquisition, bounded by ctx via gofrs
// TryLockContext. Expiry (context.DeadlineExceeded) and !ok both report
// (nil, false, nil) — skillcurator's long-standing contract. A
// non-positive retryDelay defaults to 10ms (gofrs would busy-spin on
// time.After(0)).
func TryLockContext(ctx context.Context, path string, retryDelay time.Duration) (func(), bool, error)
```

The fresh-handle-per-acquisition rationale (flock is per
open-file-description; a shared handle would not exclude same-process
callers) is carried into the package doc. Lock files stay retained after
unlock, as before, at all migrated sites. Timeout/retry constants stay
per-caller: skillcurator keeps `recordUseLockTimeout = 2s` /
`recordUseLockRetryDelay = 10ms` and passes them in.

### Migrated sites

| Site | Migration |
| --- | --- |
| skillcurator `lockState` (`skillcurator.go:168`) — MkdirAll(Dir(StateFile), 0750) + fresh handle + blocking-or-`TryLockContext(10ms)` | **Migrated.** `filepath.Dir(lockPath) == filepath.Dir(StateFile)` (lock path is `StateFile + ".lock"`), so the helper's MkdirAll is the identical directory/mode. `lockState` signature and `locked=false, err=nil` expiry contract unchanged; `errors`/`flock` imports dropped |
| permissions `lockStableRulesFile` (`stablerules.go:139`) — MkdirAll(Dir(path), 0750) + fresh `flock.New(path + ".lock")` + blocking | **Migrated** (identical shape). Thin wrapper kept so all `Save`/`Remember`/`Revoke`/`Reset` call sites are unchanged |
| securitylog `Verify` (`securitylog.go:277`) — fresh `flock.New(sel.lock)` + blocking `Lock`, no MkdirAll | **Migrated** — drop-in: `Verify` stats `dir` first (missing dir returns `(0, nil)` before locking), so the helper's MkdirAll on that existing dir is a no-op |
| securitylog `New`/`Append` field-held lock (`securitylog.go:74,98,220`) | **Not migrated** — the `*flock.Flock` handle is stored in `Log` and re-locked/unlocked repeatedly over the Log lifetime; the helper's fresh-handle-per-acquisition shape does not model that without restructuring `Log`. Documented divergence (code comment at `Verify`) |
| session autosave `AcquireLock` (`autosave.go:136`) — single non-blocking `TryLock` + stale-heartbeat diagnostics, handle retained in `LockFile.fl` for `Release` | **Not migrated** — semantics deliberately differ (instant single attempt vs blocking/bounded-retry; `LockFile` retains the `*flock.Flock` itself). Documented divergence |

Error-wrapping note: callers keep their domain prefixes
(`skillcurator: lock state:`, `lock stable rules:`,
`securitylog: lock verification:`), now wrapping the helper's
`create lock directory:` / `lock file:` errors. The mkdir failure text is
therefore nested under the domain lock prefix instead of the old distinct
`create state dir` / `create stable rules directory` strings; no tests
asserted those strings, and lock semantics/error presence are unchanged.

### Tests

New `internal/filelock/filelock_test.go` (external test package, proving
the exported API): parent-dir creation + lock-file retention + double
unlock; immediate `TryLockContext` success; contended `TryLockContext`
expiry returning `(false, nil)` within its bound; contender acquiring
after holder release (retry loop); reacquire after release.

## Verification (this worktree)

- `gofmt` clean on all touched packages; `go vet` clean on touched packages.
- `go build ./...` — pass.
- `go test ./internal/intelligence/skillcurator/ ./internal/permissions/
  ./internal/securitylog/ ./internal/session/ ./internal/lsp/
  ./internal/observability/...` — all pass, unchanged suites.
- `go test ./internal/filelock/ ./internal/features/session/` — pass
  (new helper tests; live rewind family untouched logically, comments only).
- Broader affected consumers, also pass: `go test ./cmd/ ./internal/tool/
  ./internal/engine/ ./internal/daemon/`.

Net: ~1,840 deletions vs ~420 additions including the new `filelock`
package (79 + 132 test lines) and this plan doc — almost all deletions are
the four orphan families and their tests.
