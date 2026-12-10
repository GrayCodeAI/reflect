# Top20 improve6 batch A: curator cross-instance locking + audit single-write records

Base: `main` @ 343e8051. Branch: `feat/improve6-batch-a`.
Source: `/tmp/opencode/top20-audit7.md` candidates 1 (curator locking) and
3 (AuditLog two-write records), renumbered here as Items 1–2.

## Evidence (current code at base)

### Item 1 — curator state lost updates across instances/processes

- Live path builds a **fresh** `Curator` per skill invocation
  (`internal/intelligence/skillcurator/record.go:17-22`, called from
  `internal/tool/skill.go:125`), so the per-instance `sync.Mutex`
  (`skillcurator.go:75`) guards nothing across calls: two concurrent
  invocations each `load()` (`:106`) the same state, mutate their own copy,
  and `save()` (`:128-146`) overwrites the other. Cross-process (parallel
  `reflect` runs + `reflect skills curator` CLI, `cmd/skills_curator_cmd.go`)
  is the same shape for usage counts and pins.
- `save()` also writes a **fixed** tmp name (`StateFile + ".tmp"`, `:141`),
  so concurrent savers share one tmp file before the rename.
- An advisory-lock precedent exists in-repo: `internal/securitylog`
  (`flock.New(...).Lock()` around verify, `securitylog.go:277-282`, blocking
  lock + reload-under-lock in `Append` at `:220-228`) and
  `internal/permissions/stablerules.go:139-149` (`lockStableRulesFile`:
  MkdirAll + fresh `flock.New(path + ".lock")` per acquisition). Neither
  exports a reusable helper — securitylog's `lock` is a private field and
  its `Verify` constructs `flock.New` directly — so skillcurator mirrors the
  pattern locally with its own helper over the already-direct
  `github.com/gofrs/flock` dependency (no `go.mod` change).
- Impact grew when recording flipped default-on (improve4-a): every skill
  invocation now does an unlocked read-modify-write of the shared state file.

### Item 2 — AuditLog records written in two Write calls

- `AuditLog.Record` does `a.f.Write(data)` then `a.f.Write([]byte("\n"))`
  (`internal/tool/audit.go:70-71`) under a **per-instance** mutex (`:34,52`).
- The engine opens one `AuditLog` per `ToolService`
  (`internal/engine/tool_service.go` `ensureFileAuditLog`), so concurrent
  sessions/subagents/daemon requests hold different instances (different
  mutexes, different open file descriptions) appending to the same daily
  file. Handle A's JSON can land between handle B's JSON and its newline,
  producing merged/invalid lines that `TodayEntries` silently drops
  (`audit.go:184-187`).
- The quota-history writer in the same batch got this right: one bounded
  write for all lines (`internal/engine/usage_limits.go:786-789,816`).

## Design

### Item 1 — `withStateLock`-style helper + reload-under-lock + unique temps

New helpers in `skillcurator.go` (lock ordering: instance mutex →
flock, consistently everywhere; `load()`/`save()` never acquire either):

- `lockState(timeout)` — MkdirAll the state dir (0750), then a **fresh**
  `flock.New(StateFile + ".lock")` per acquisition. Fresh handles matter:
  flock locks are per open-file-description, so distinct handles from other
  instances/processes (and other goroutines via other instances) genuinely
  contend; sharing one `*flock.Flock` across goroutines would not exclude
  same-process callers on the same fd. The `.lock` file is retained after
  unlock (presence is meaningless; the kernel releases ownership on crash —
  same stance as `stablerules.go:137-138`).
  - `timeout <= 0`: blocking `Lock()` (CLI/background mutators).
  - `timeout > 0`: `TryLockContext` with a context deadline, retrying every
    10 ms. Returns `locked=false, err=nil` on timeout so callers can skip.
- `load()` now **resets** state (including the resolved `pinned` map) on
  every successful read — previously `pinned` only accumulated, so an
  unpin by another instance could never be observed. Missing file resets
  to empty state (matches `readStableRuleState` in stablerules); a parse
  error leaves in-memory state untouched and aborts the mutation rather
  than clobbering unreadable state with a fresh copy.

Every mutator now runs: `mu` → flock → `load()` (reload) → mutate → `save()`:

- `RecordUse` — **bounded** try-lock (`recordUseLockTimeout = 2s` ceiling,
  10 ms retries). On timeout or lock/load error it skips recording and
  returns silently: best-effort semantics unchanged (recording failures
  never fail the tool, `record.go` contract preserved). In practice holders
  keep the lock for a small JSON load+save (sub-ms to a few ms), so waiters
  acquire almost immediately; 2 s is only the ceiling for a wedged holder.
  `RecordUse` delegates to an internal `recordUse(name, timeout)` so tests
  can shrink the bound without a mutable package var.
- `Pin`, `Unpin`, `Archive`, `MaybeRun`, `ForceReview` — blocking lock.
  Reload errors and lock errors are returned (these are explicit CLI/review
  operations, not the recording hot path). `Archive` checks the pinned set
  and moves the directory while holding both locks; the rename is a fast
  local-FS op and `reviewLocked`/`moveToArchiveLocked` re-enter nothing, so
  no deadlock. `MaybeRun`'s stale "unlock for the file walk" comment is
  corrected (it never unlocked).
- `save()` writes via `os.CreateTemp(dir, base+".tmp-*")` (unique name per
  save, 0600, `Sync`, cleanup-on-failure, rename into place) instead of the
  fixed `.tmp` sibling — same mechanics as
  `writeStableRulesAtomically` (`stablerules.go:283-319`). Even unlocked
  savers can no longer share/rename each other's partial file.

Consequence (honest): unsaved in-memory edits made behind the curator's
back (only tests do this today — backdating `LastUsed`) are discarded by
the reload. Production mutators always save under the lock, so disk and
memory never diverge in real flows; the three affected tests now persist
their backdating through a `backdateUsage` helper that sets + saves.
`List()` remains an in-memory read (no flock, no reload) — a long-lived
instance can show stale status until its next mutation, as before; fresh
CLI invocations construct a new `Curator` and are exact.

### Item 2 — single Write per audit record

`Record` now marshals once and does one `a.f.Write(append(data, '\n'))`
(the rotate-then-write path funnels through the same single write site, so
it is single-write too). A comment at the write site records why: one
`O_APPEND` write is atomic-ish for small writes on POSIX, which is the
only cross-handle guarantee available without a lock file.

Honest limits: this does **not** fully solve multi-process interleave —
POSIX does not guarantee atomicity for arbitrarily large writes or on
non-local filesystems, and there is still no cross-handle lock. Audit
lines are small (bounded by path length), so in practice one write per
record per `O_APPEND` handle cannot interleave on local filesystems; the
per-instance mutex still serializes same-handle goroutines. Swallow-all
errors contract unchanged; rotation behavior unchanged.

## Out of scope

- `List()` reload-under-lock / read freshness for long-lived instances
  (above).
- Any cross-process lock for AuditLog (flock per record would serialize
  all handles; judged disproportionate for an append-only audit trail —
  revisit only if merged lines are ever observed in practice).
- Curator state schema, pin/archive semantics, CLI surface: unchanged.

## Tests

- `internal/intelligence/skillcurator` (new `skillcurator_lock_test.go`):
  - `TestCuratorCrossInstanceNoLostUpdates` — two instances constructed
    before any writes; interleaved `RecordUse`/`Pin` from both; a fresh
    instance sees merged counts and both pins (fails without reload).
  - `TestCuratorConcurrentRecordUseExactCounts` — 16 goroutines, each its
    own instance, barrier-synchronized overlapping `RecordUse`×3 plus a
    distinct `Pin`; final fresh-instance counts/pins exact.
  - `TestCuratorRecordUseSkipsWhenLockHeld` — external flock held;
    `recordUse` with a 100 ms bound returns promptly (bounded, not
    blocking) and records nothing; after release, recording works.
  - Existing backdating tests updated to persist via `backdateUsage`.
- `internal/tool` (`audit_open_test.go`):
  - `TestAuditLogRecordConcurrentHandles` — two `AuditLog` handles
    (independent fds) on the same daily file, 500 concurrent records each;
    every line parses as JSON and the count is exact (run under `-race`).
  - Rotate test additionally asserts the rotated file is exactly one
    parseable line.
- Single-process behavior covered by the pre-existing suites in both
  packages (full-package runs, not only the `-run Curator|Audit` filter).
