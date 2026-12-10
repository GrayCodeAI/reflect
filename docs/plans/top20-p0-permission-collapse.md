# P0-1: Permission Collapse and Single Default

Status: Implemented
Source: Claude/Codex/Hermes/Mastra permission layering (mode × ordered rules × sandbox × hard floor); report `reports/Top harness features for Reflect.md` §P0-1 (G01+G03, discrepancies D4/D5)

## Existing (at main@8525e51a, verified by audit)

- Five autonomy tiers in settings/engine (`internal/engine/safety/autonomy.go:10-20`: Supervised/Basic/Semi/Full/YOLO), five display names (Scout/Builder/Operator/Autonomous/Always Ask), Ctrl+L cycling only three of them.
- Three different defaults: session path Semi (`cmd/options.go:503-505`), exported `DefaultAutonomy = AutonomyFull` (`cmd/autonomy_tiers.go:27`), inspection Supervised (`cmd/permissions.go:247-249`).
- Four rule stores consulted at decision time: persisted exact rules, then RememberedRules → UnifiedGrants → PermissionMemory (`permission_engine.go:426-433,562-588`); `Rules` was seeded once from Memory at construction, so post-construction Memory writes were visible only via the fallbacks, and seeded exact grants lost their identity in conversion.
- Spec-stage gate inline in `evaluateToolDecision` (`permission_engine.go:402-407`).

## Decision

Adopt-host (G01+G03). Concepts only; no provider/Relay code.

### Three modes, legacy names as deprecated aliases

Canonical modes are `Manual` (0), `Semi-auto` (2) and `YOLO` (4) in
`internal/engine/safety/autonomy.go`. The sparse values keep the persisted
encoding for the surviving tiers. Retired names are compile-time aliases of
the collapsed modes (`AutonomySupervised`/`AutonomyBasic` = Manual,
`AutonomySemi`/`AutonomyFull` = Semi-auto) and retired numeric values
migrate on load/policy evaluation: **Basic→Manual, Full→Semi-auto** —
always stricter-or-equal, never loosening a persisted choice (a Full user
now asks on unsafe writes/other tools; a Basic user now asks on reads too).
`NormalizeAutonomyLevel`, `MigrateLegacyAutonomyValue` (engine) and
`MigrateLegacyAutonomySetting` (settings, schema v2, idempotent) implement
the mapping at every load/merge/evaluation boundary, so settings written
by older binaries load unchanged in shape: `autonomy` int meanings 0/2/4
are preserved, 1/3 rewrite to 0/2 on next save, and a persisted non-zero
value is preserved as an explicit choice so migrated Manual (0) is not
confused with unset.

Profile semantics collapse with the tiers: Manual = former Supervised
(ask everything), Semi-auto = former Semi (safe classifier-gated writes and
shell only), YOLO unchanged. An explicit `auto_execute_bash=false`
override still forces a prompt even for safe shell commands in Semi-auto.

### One default

`safety.DefaultAutonomyLevel = AutonomySemiAuto` is the single exported
default. `cmd.DefaultAutonomy` aliases it, and one resolver,
`resolveAutonomyFromSettings(autonomy, explicit)`, is used by session
startup (`cmd/options.go`) and permission inspection (`cmd/permissions.go`);
the permissions-center reset/effective-tier paths use the same constant.
Direct engine construction still defaults to the fail-closed zero value
(Manual) — library callers get no silent auto-approval — while every
install-facing entry point resolves unset installs to Semi-auto.

### Approval UX (G03)

`safety.AllAutonomyLevels()` is the one mode list. The Ctrl+L cycle, the
tier picker (`allAutonomyTiers`), the status bar and the permissions
center all derive names/order from it: exactly Manual → Semi-auto → YOLO,
with a plain cycle (the old Supervised double-press guard is gone; landing
on Manual only ever asks more). Retired tier names remain accepted as
input aliases in `/autonomy tier`, `/policy`, `--autonomy` and daemon
flags.

### Single consulted rule store (migration + freeze)

`RememberedRules` is now the only store the decision path consults
(`lookupRememberedRule` reads `pe.Rules.Check` and nothing else; the
exact-rule pre-check in `evaluateToolDecision` is removed).
`MigrateLegacyRules` performs the read-once migration of PermissionMemory
grants, UnifiedGrants grants and persisted stable-id exact rules into
`Rules` (exact rules keep their exact identity; the stableid kind carries
no tool name, so migrated rules use tool `*` with the identity still
required — the same reach the legacy resolver had across Bash/PowerShell
and Write/Edit), then freezes the legacy stores as decision inputs:

- PermissionMemory stays the writable session facade: an attached mirror
  writes every mutation (and Reset-removals) through into `Rules`, so
  existing callers/tests that write session rules keep working.
- Persisted exact rules are reconciled into `Rules` at construction, on
  first use after a store is assigned, and at permission-service mutation
  points (SetExactRuleStore / RememberExact / RevokeExact / SetMemory /
  ReplaceSessionRules / policy-snapshot install). Revoked rules are
  removed from the primary store.
- Inside the primary store, deny wins over allow (the G01 rule), which
  slightly strictens one legacy corner: a persisted exact *allow* no
  longer shadows a session deny for the same action.

Documented follow-up / boundary: writes made directly to a
`StableRuleStore` after it was assigned to an engine (bypassing
`PermissionService.RememberExact/RevokeExact`) are picked up on the next
assignment/migration boundary, not live — the store is frozen as a
decision input by design. Display surfaces (`PolicyView`,
`/autonomy rules`) still render the legacy views (session grants plus the
persisted exact list separately); migrating display onto `Rules.Grants()`
is a follow-up, not required for decision correctness.

### Spec gate → workflow-layer guard

The spec-stage logic moved verbatim into
`internal/engine/safety/workflow_guard.go` as `SpecWorkflowGuard` — a named
workflow-layer guard with its own state (stage/slug/completion mask/test
allowance/prompt callback). The tool execution layer already enforced it
via `PermissionService.SpecStageDecision` before the permission check; the
engine now invokes the same guard as a named step instead of carrying the
gate inline. A full relocation of the *invocation* out of the engine was
not taken: direct engine callers (inspection preview, snapshot preview,
and the safety package's own tests) rely on `CheckToolDecision`/
`EvaluateTool` applying the gate, and removing it there would silently
re-open spec-stage writes on those paths.

Engine decision order is now documented as: DryRun → governance ceiling →
never-allow → PreToolUse hooks → spec workflow guard → destructive hard
floor → primary rule store → untrusted/unknown prompt → mode +
classifiers → bypass → prompt. Governance remains ahead of hooks (hooks
can only deny, never grant, so no hook can loosen the ceiling); the hard
floor (never-allow + destructive commands) survives every mode.

## Verification

- Golden decision-table tests (tier × tool × classifier, hard floor in
  every mode): `internal/engine/safety/permission_collapse_test.go`.
- Migration tests: legacy Memory/UnifiedGrants/exact-rule migration into
  the primary store, post-migration mirrored writes, idempotent re-migration,
  revoke reconciliation (`permission_collapse_test.go`); old settings →
  new encoding (`internal/config/settings_test.go`); tier-name/value
  migration (`autonomy_test.go`, `cmd/autonomy_tiers_test.go`,
  `cmd/permissions_center_test.go`).
- Grep proof: `TestSingleConsultedStore_GrepProof` asserts the lookup and
  the core evaluator reference only `pe.Rules.Check` (no
  UnifiedGrants/Memory/ExactRules consultation).
- `go test ./internal/engine/safety/... ./internal/permissions/...`,
  `go build ./...`, gofmt/vet on changed packages.
