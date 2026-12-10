# Improve2 batch C: PolicyView onto `Rules.Grants()` + classifier-audit persistence

Status: Implemented on `feat/improve2-batch-c` (base `main` 0c2907c5).
Sources: `/tmp/opencode/top20-audit4.md` candidates 3 and 4; closes the
display follow-up recorded in `docs/plans/top20-p0-permission-collapse.md`
("migrating display onto `Rules.Grants()` is a follow-up") and the
persistence deferral recorded in `docs/plans/top20-improve-batch-d.md`
(classifier audit Out of scope).

## Item 1 — `PolicyView` onto the primary rule store (`Rules.Grants()`)

### Problem

Decisions consult only the single primary store (`pe.Rules.Check`,
`permission_engine.go` `lookupRememberedRule`), but `PolicyView`
(`permission_service.go`) displayed the legacy stores
(`UnifiedGrants.All` / `Memory.Grants`). Display could therefore diverge
from decisions: a rule present only in `Rules` (e.g. migrated after the
legacy stores were frozen) was decided from but not shown, and the
persisted exact rules migrated into `Rules` were shown twice (once in
`Grants`, once in the `ExactRules` appendix rendered by
`cmd/permissions_center.go`). `RememberedRules.Grants()` had zero
production callers.

### Mapping (display only — decisions unchanged)

| Source row in `Rules` | `PolicyView.Grants` | Appendix (`ExactRules`) |
| --- | --- | --- |
| Session glob / tool-wide rule (incl. migrated `Memory` rules) | Shown as `Grant{Tool, Pattern, Exact:false, Allow, Source, Scope, Expires, Label}` | — |
| Session exact rule (`AlwaysAllowExact`, scope session) | Shown with `Exact:true`, `Pattern` = literal identity | — |
| Persisted exact rule migrated from the stable-id store (tool `*`, pattern = identity, scope project) | **Suppressed** (deduped, see below) | Shown once via `exact.List()` |
| Expired rule (`!Active(now)`) | Hidden | — (stable-id rules carry no expiry) |

Corrections the naive swap needs, both implemented:

1. **Expiry filtering + fidelity in `RememberedRules.Grants()`**
   (`internal/permissions/remembered.go`). `Grants()` now delegates to
   `GrantsAt(time.Now())`, which skips rules failing
   `RememberedRule.Active(now)` (the same predicate `Check` applies) and
   carries `Expires` (copied `*time.Time`) and `Scope` into the returned
   `Grant`s. Previously neither was applied/carried. `PolicyView`
   additionally re-checks `Grant.Active(now)` defensively at the display
   boundary.
2. **Exact-rule dedupe in `PolicyView`**
   (`permission_service.go`). Grants are first deduped by
   `(tool, pattern, exact, allow)` — the same key `UnifiedGrants.All`
   used for the old display — keeping the first occurrence. Then any
   grant matching a persisted exact rule's migrated form
   (tool `*`, exact, pattern = canonical identity with the
   kind-prefix up to the first NUL stripped, allow from the snap's
   decision) is dropped from `Grants`, because that rule is already
   represented exactly once in the `ExactRules` appendix. Session exact
   rules (concrete tool, scope session) never match a migrated key
   (tool `*`) except for a coincidental `*`-tool session rule with the
   same identity+decision, which is still displayed once via the
   appendix — correct display count either way.

`PolicyView` now takes the service write lock and calls
`MigrateLegacyRules()` before reading `Rules.Grants()`, so an engine
built as a struct literal (legacy stores populated, `Rules` nil) is
migrated at the display boundary exactly as the decision path's lazy
`ensurePrimaryRuleStore` would migrate it on first `Check`. Migration
is idempotent (`RememberedRules.Add` dedupes by decision tuple), and
mutation happens under the service lock, never under the read lock.
`PermissionView` shape is unchanged (`Grants` + `ExactRules`), so
`cmd/permissions_center.go` presentation and its tests move minimally:
counts derived from `Grants` no longer double-count persisted exact
rules (they remain counted separately as "; N persisted exact").

Decisions are untouched: no change to `Rules.Check`, `lookupRememberedRule`,
migration mirrors, or `RememberedRules.Add/RemoveRule`. The parity test
asserts `EvaluateTool` outcomes (grant_allowed / grant_denied / ask at
Manual) match the displayed set for migrated, exact, session-exact and
expired rules, and that repeated `PolicyView` calls (and mutating the
returned view) do not change any decision.

## Item 2 — persist classifier-audit entries to the security log

### Problem

Batch D shipped the in-memory `/autonomy audit` ring
(`classifierAuditLog`, 256 entries) but deferred persistence. The stated
purpose of that surface is accumulating decision data for a future
default-on call (`top20-p1-classifier-auto.md`); a memory-only ring
loses that data on restart. `safety` has no security-log handle by
design (policy core stays decoupled from storage), so persistence is
mirrored on the quota-alert seam instead.

### Seam (mirrors `recordUsageAudit`, `usage_limits.go`)

- `safety.PermissionEngine.OnClassifierDecision`
  (`ClassifierDecisionHookFunc func(ClassifierAuditEntry)`), mirroring
  `ApprovalHook`. Invoked beside the ring write in the single `audit`
  closure inside `classifierDecision`, so **every** audited outcome
  fires it exactly once: approve, deny, unknown verdict, seam error,
  timeout, dangerous-blocked (no model call spent), unavailable seam,
  and loop-guard fallthrough (including the interactive fallthrough to
  the human prompt, which is audited with verdict `loop_guard`).
  The entry is built once (timestamp stamped at construction) and the
  same value goes to the ring and the hook. Hook invocation is
  panic-guarded and fail-open: a misbehaving or unavailable sink can
  never change or block a permission decision.
- Propagation: copied in `clone()` alongside `classifierAudit`
  (shared-service semantics, like `ApprovalHook`/`Metrics`). Snapshot
  evaluation (`CheckToolSnapshot`) builds its engine via `clone()`, so
  the hook travels with snapshot decisions without becoming snapshot
  scalar state; `ApplyPolicySnapshot` does not clear it.
- `PermissionService.SetClassifierAuditSink(fn)` stores the sink and
  installs it on the live engine (reinstalled by `WithEngine`, like the
  pending-approval hook). `Session` construction
  (`newSessionWithServices`, which also builds sub-sessions) installs
  `Session.recordClassifierDecision`, which:
  - skips evaluation sessions (`evalStateDir != ""`), mirroring
    `recordUsageAudit` — checked live at decision time, so
    `isolateEvaluation` ordering does not matter;
  - appends one `classifier_decision` entry to the session's
    tamper-evident `securitylog` via the lazy `secLog().record`
    (same handle quota alerts and denials use);
  - severity `info` for verdict `approve`, `warning` otherwise
    (mirrors `tool_exec`=info / `denied`=warning precedent);
  - detail is hash-only by construction:
    `verdict=<v> reason=<r> model=<m|-> latency=<d> args_hash=<sha256>`
    with the tool in the event's `Tool` field and the session id from
    `executionGraphSessionID()`. Raw tool arguments are never stored —
    `ClassifierAuditEntry` carries only `ClassifierArgsHash`, so a
    secret in args cannot appear in the entry (asserted by test).
    Append failures are dropped with the log's single warning
    (`securityLog.record` fail-open), never affecting the decision.

### Gating decision

No new env gate. Mirroring the quota seam (quota alerts append
unconditionally when they fire), a decision is appended **whenever the
classifier stage audited one** — which only happens when classifier
auto is enabled (`settings.classifier_auto` **and**
`REFLECT_CLASSIFIER_AUTO=1` at the host wiring boundary) and the call
reaches the execution-stage classifier. Disabled mode and preview
(`EvaluateTool`) evaluations never reach the `audit` closure, so they
write nothing (asserted by test: no log file is even opened). The
in-memory ring remains the `/autonomy audit` surface; the security log
is the durable, hash-chained record. Synchronous append per decision
is acceptable: classifier decisions are rare relative to tool calls
(one model consultation each, or zero when blocked/guard-tripped).

## Tests

- `internal/permissions`: `Grants` filters expired rules, carries
  `Expires`/`Scope`, and `GrantsAt` is deterministic at a fixed `now`;
  `Check` parity for an expired vs active rule.
- `internal/engine` (`TestPermissionService_PolicyViewMatchesEngineRules`):
  migrated session glob, session exact, persisted exact (shown once,
  in the appendix only) and expired rules — display set vs
  `EvaluateTool` grant_allowed/grant_denied/ask parity; decisions
  identical before/after repeated `PolicyView` calls (display-only).
- `internal/engine/safety`: `OnClassifierDecision` fires once per
  audited outcome (approve incl. model/latency/hash fields, deny,
  dangerous-blocked, loop-guard fallthrough) and survives `Copy()`
  (clone propagation); disabled mode fires nothing.
- `internal/engine` (`TestClassifierDecisionPersistsToSecurityLog`):
  a secret-bearing Bash call through `PermissionService` appends one
  `classifier_decision` entry; `securitylog.Verify` passes over the
  temp log dir, `Entries` shows tool/verdict/reason/model/latency/
  args_hash, and the raw secret appears nowhere in the entry;
  eval-session and disabled-mode counterparts write nothing.
- Existing `TestPermissionService_PolicyViewIsPresentationSnapshot` and
  `TestPermissionService_SetMemoryRewiresUnifiedGrants` continue to
  pass against the new source (snapshot still mutable-proof).

## Out of scope

- No change to decision precedence, migration semantics, or the
  persisted exact-rule store format.
- No change to classifier verdict policy, loop guard, or the
  env/settings dual gate; default-on promotion remains a product
  decision now backed by durable data.
- `/autonomy audit` still renders the in-memory ring (unchanged);
  reading historical classifier decisions back from the security log
  into that surface is a follow-up.
