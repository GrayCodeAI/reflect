# Follow-up: rolling quota windows for UsageLimits quotas

Status: Implemented (tests pass — see Verification)
Supersedes the deferred item in `docs/plans/top20-p1-limits-policy.md`:
"quota period windows (counters are cumulative; `Reset` is the host/manual lever)".
Source: P1-11 quota axes (`project_token_quota`, `project_cost_quota_usd`,
`agent_token_quota`, `agent_cost_quota_usd`) over the persisted counters in
`internal/engine/usage_limits.go` (`QuotaStore`); alerts fire at 80%/100% once per
scope/axis via slog, a TUI `content` event, and a `usage_quota_alert` security-log
entry. That delivery path is unchanged; only the counter keying and persistence
change here.

## Decision

One global window for all quota axes, configured in the existing `usage_limits`
settings section:

```json
{
  "usage_limits": {
    "project_token_quota": 1000000,
    "project_cost_quota_usd": 50.0,
    "agent_token_quota": 200000,
    "agent_cost_quota_usd": 10.0,
    "quota_window_seconds": 86400
  }
}
```

- `quota_window_seconds` > 0 buckets the persisted project/agent counters into
  windows of that length. **0/unset = cumulative counters — exactly the
  pre-window behaviour** (same totals, same alert dedupe, no window fields in
  alerts). A window with no quota axes set is still fully zero-config:
  `UsageLimits{QuotaWindow: …}` alone has `IsZero() == true`, installs no budget
  and no quota store, and writes no file (regression-tested at engine, settings
  and cmd layers).
- Engine surface: `UsageLimits.QuotaWindow time.Duration` (`quota_window`),
  mapped onto `QuotaLimits.Window` in `Session.SetUsageLimits`;
  `cmd/options.go:usageLimitsFromSettings` maps the seconds int.
  `UsageLimits.Validate` rejects a negative window; the settings validator
  rejects a negative `quota_window_seconds`.
- The key is get/set-able as `usage_limits.quota_window_seconds` via
  `SettingValue`/`SetGlobalSetting`, merges like the other `usage_limits.*`
  fields (positive override wins), and inherits the section rule: repo-local
  `.reflect/settings.json` cannot carry `usage_limits`
  (`projectSafeSettings` strips it), so a repository cannot loosen the window.
- Per-quota/per-axis distinct windows (e.g. hourly tokens but daily cost) were
  deliberately not added: one window keeps the bucket keying and the
  once-per-scope/axis/window alert contract simple, and matches the deferred
  item's scope. It can be layered on later without changing the file format
  (buckets are already keyed).

## Bucket semantics (rotation)

- Counters are keyed by **(scope, key, window bucket)**: scope is
  `project`/`agent`, key is the project path or agent type (unchanged), and the
  bucket is the **epoch-aligned fixed window** containing "now" —
  `bucketStart = floor(now / window)`, identified by its Unix-nano start. Fixed
  aligned buckets (rather than a sliding per-event window) are what "counters
  keyed by bucket with automatic rotation" buys: every process with the same
  clock agrees on the current bucket, rotation is a key change, and the bucket
  start is printable/auditable. This is the same model as the hourly/daily
  buckets in `internal/token.UsageTracker`, generalised to any length.
- Rotation is automatic on **read and write**: `Record` prunes the scope's
  expired buckets and adds to the new bucket; `Counter` prunes expired buckets
  in memory and reports the current bucket (not-ok when the current bucket is
  empty — nothing is written by a read). A clock that jumps several windows
  just lands in the then-current bucket; missed windows are not replayed.
- **Alerts fire once per scope/axis/window**: the 80%/100% dedupe state
  (`Alerted`) lives in the bucket counter, so a new bucket starts with clean
  dedupe and the same crossing re-fires there — and only there. `QuotaAlert`
  gains `WindowStart` (UTC bucket start, zero when cumulative) and `Window`;
  the alert `Detail`, the slog line and the security-log entry name the window
  start when windowed. Quotas remain soft (alert-only); rotation does not make
  them hard stops.
- Expired buckets are **discarded on rotation, not archived**, keeping the
  persisted file bounded to (at most) the current bucket per scope. History is
  not lost socially: the usage ledger and the security log already record the
  underlying usage/alerts. `Reset(scope, key)` still drops a scope entirely
  (all buckets) as the manual lever.
- The store clock is injectable: `NewQuotaStoreWithClock(path, limits, now)`
  (`NewQuotaStore` keeps using `time.Now`; `Session.SetUsageLimits` uses the
  default clock). Buckets derive from the local clock, so a backwards clock
  jump can revisit an earlier bucket — its counters/dedupe there are whatever
  that bucket still holds in the file. Documented limitation, same class as
  every local-clock window implementation.
- Known toggle semantics: switching `quota_window_seconds` between runs is
  supported via the flat mirror (below) — cumulative mode continues from a
  `0` bucket seeded from the last synced current window, and re-enabling
  windows picks the current bucket up again. Toggling repeatedly inside one
  window is an operator action with operator consequences; nothing is
  double-counted into a bucket, but records made in cumulative mode are not
  retroactively attributed to that window's bucket.

## Persisted format and v1 migration

`usage_quotas.json` is now **version 2**:

```json
{
  "version": 2,
  "projects": {
    "/repo/a": {
      "tokens": 1100, "cost_usd": 2.5, "requests": 3,
      "alerted": {"tokens_80": true, "tokens_100": true},
      "window_start": 1767225600000000000,
      "windows": {
        "1767225600000000000": {"tokens": 1100, "cost_usd": 2.5, "requests": 3,
                                "alerted": {"tokens_80": true, "tokens_100": true}}
      }
    }
  },
  "agents": {}
}
```

- `windows` maps bucket-start Unix nanos → that bucket's
  `{tokens, cost_usd, requests, alerted}`. The cumulative bucket key is `"0"`.
- The flat v1 fields (`tokens`/`cost_usd`/`requests`/`alerted`) are kept as a
  **mirror of the current bucket**, re-synced on every save. Older builds
  reading a v2 file therefore still see — and would write back — the current
  window's values (their extra `windows` data would be dropped on such a
  downgrade write; the counters themselves survive). Saves always stamp
  `version: 2`; a file with a newer version is refused rather than silently
  rewritten.
- **v1 → v2 migration (on first load after upgrade, persisted on next
  save): old cumulative counters are treated as the current window's
  values** — copied into the current bucket (or the `"0"` bucket when the
  store is cumulative) with their `alerted` state intact. Rationale over
  archiving-and-forgiving: enabling a window must not silently grant a fresh
  quota (the pre-window usage was real spend against the operator's ceiling)
  and must not re-fire already-fired 80% alerts in the first window. The
  tradeoff is documented and deliberate: usage accumulated before windows were
  enabled counts against the first window, and expires normally at the next
  boundary. The same rule migrates a `"0"`-only cumulative v2 file when
  windows are first enabled. Expired real buckets are never seeded into a new
  bucket — only the flat/`"0"` cumulative shape migrates.
- Loading is read-only: migration is in-memory until the next
  `Record`/`Reset` save, so a read-only inspection (or a crash before any
  record) leaves the v1 file byte-identical.

## Verification

- `go build ./...` — clean. `go vet` on `internal/engine`, `internal/config`,
  `cmd` — clean. `gofmt -l` on touched files — clean.
- `go test ./internal/engine/ -run 'Usage|Quota' -count=1` — pass, including
  the pre-existing quota/stream tests unchanged and the new tests in
  `internal/engine/usage_quota_window_test.go`:
  - bucket rotation with an injected clock (`NewQuotaStoreWithClock`):
    counters accumulate in-bucket, read-rotation reports the new bucket empty,
    writes start from zero, and the persisted file is version 2 holding only
    the current bucket with the flat mirror synced;
  - alert re-fire in a new window: the 80% warning and the 100% limit fire
    again in bucket 2 (stamped with `WindowStart`/`Window`, window named in
    `Detail`) and stay deduped within it;
  - compat load of a hand-written v1 file: values and `tokens_80` alert state
    migrate into the current bucket (no re-fire at 90%, 100% still armed),
    agents migrate too, the next save rewrites version 2, and a cumulative
    open of the same file reproduces pre-window behaviour (`"0"` bucket);
  - zero-config regression: with no window, advancing the clock 72h never
    rotates; a window alone keeps `IsZero()`, negative windows fail
    `Validate`, and quota+window installs a windowed store on the session;
  - rotation-on-read from a fresh store over a file written in an earlier
    bucket.
- `go test ./internal/config/ -run UsageLimits -count=1` — settings JSON
  round-trip, merge semantics, `usage_limits.quota_window_seconds` setting
  key, and negative-value validation for the new field.
- `go test ./cmd/ -run UsageLimits -count=1` — `quota_window_seconds` maps to
  `engine.UsageLimits.QuotaWindow`, and window-only settings stay unlimited.
- Full `go test ./internal/engine/ -count=1` — pass. Full
  `go test ./internal/config/ ./cmd/ -count=1` — pass.

Out of scope / deferred: per-axis windows, sliding (per-event expiry) windows,
archiving expired buckets to a history file, network quota alerts (still
local-only by design), and mission-worker quota attribution (workers still
draw only the per-run hard axes; quotas accrue on the session that records
usage, as before).
