# P1-11: UsageLimits + local policy ceiling (G17/G21/G44)

Status: Implemented (tests pass — see Verification)
Source: Pydantic usage limits (<https://pydantic.dev/docs/ai/usage-limits>), Copilot org-policy shape (<https://docs.github.com/en/copilot/how-tos/use-copilot-agents/cloud-agent/customize-the-agent-environment>); report `reports/Top harness features for Reflect.md` P1-11, audit `research_notes/Top harness features for Reflect/reflect_audit.md` §10/§12
Existing: per-session `MaxBudgetUSD` only (`internal/config/settings.go:44`, enforced `internal/engine/stream.go:760-761`); governance fail-open until a policy loads (`internal/governance/governance.go:120`); `AutonomousBudget` (`internal/engine/autonomous_budget.go`) tracked turns/tokens/time/continuations but was not wired into the stream loop; `lifecycle.LimitTracker` enforced per-request tool/file/bash caps with shipped defaults; rolling hourly/daily/session windows lived in `internal/token.UsageTracker`.
Decision: Adopt-host (G17+G21+G44). Host-enforced `UsageLimits` checked per step in the engine loop, tracking reused from the extended `AutonomousBudget`; cumulative per-project/per-agent quotas are local persisted counters with 80%/100% alerts; governance fails closed only when a policy file is present but unloadable (absent file = documented no-ceiling, preserving the unmanaged default).

## AutonomousBudget reuse verdict

**Reuse, extended — not duplicated.** `AutonomousLimits`/`AutonomousBudget` gained the P1-11 axes (`MaxSteps`, `MaxRequests`, `MaxToolCalls`, unified `MaxBudgetUSD`/`MaxCostUSD`) with matching status counters and stop reasons. The new `engine.UsageLimits` is the host/settings-facing struct; `UsageLimits.AutonomousLimits()` maps it onto the extended budget, and the thread-safe `UsageBudget` wrapper owns the one `*AutonomousBudget`. The pre-existing enforcement points are kept and unified rather than replaced: the legacy `MaxBudgetUSD` stream check still runs first with its existing message, `Session.SetMaxBudgetUSD` now also syncs the usage budget's cost cap, and `lifecycle.LimitTracker` keeps its separate per-request tool/file/bash caps (its shipped defaults intentionally do not feed `UsageLimits`, whose zero value is unlimited).

## Limits schema (settings `usage_limits`, all zero = unlimited)

```json
{
  "usage_limits": {
    "max_steps": 25,
    "max_requests": 40,
    "token_budget": 200000,
    "wall_clock_seconds": 600,
    "max_tool_calls": 80,
    "max_cost_usd": 12.5,
    "max_turns": 0,
    "project_token_quota": 1000000,
    "project_cost_quota_usd": 50.0,
    "agent_token_quota": 200000,
    "agent_cost_quota_usd": 10.0
  }
}
```

- Per-run hard axes: `max_steps` (legacy alias `max_turns` when `max_steps` unset), `max_requests`, `token_budget` (prompt+completion, Relay-reported as recorded by the stream loop), `wall_clock_seconds`, `max_tool_calls`, `max_cost_usd` (unified with legacy `max_budget_usd`: explicit section value wins, else the resolved legacy budget — CLI flag over settings — feeds the same engine cap; `Session.SetMaxBudgetUSD` syncs both).
- Quota axes: cumulative soft ceilings over persisted counters keyed by project path and by agent type (`UsageAttribution.SubagentID`). Crossing 80% (warning) or 100% (limit_reached) fires once per scope/axis: stderr via slog, a TUI `content` stream event, and a tamper-evident security-log entry (`usage_quota_alert`). No network delivery by default; hosts may forward `QuotaAlert` details through the existing `internal/notify` completion webhook if they wish. Quotas alert only — the hard per-run stop is the axes above.
- Keys are also get/set-able as `usage_limits.*` via `SettingValue`/`SetGlobalSetting`. Repo-local `.reflect/settings.json` cannot set the section (`projectSafeSettings` strips it) so a repository cannot loosen the user's ceilings; per-project counters still key off the project path.
- Zero/absent section = unlimited with no budget installed and no quota file written (zero-config regression-tested).

## Engine loop integration

- `checkGuardConditions` (per step, before issuing the next LLM call): `UsageBudget.Check()` surfaces steps/tool-calls/wall-clock trips recorded at iteration end and between steps.
- After each LLM response (beside the legacy budget check): `RecordRequest(relayTokens, absoluteSessionCostUSD, partial)` — trips (requests/tokens/cost/wall-clock) stop before that step's tool batch.
- At iteration end (after tool execution): `RecordToolCalls` + `RecordStep`, so the final permitted step completes before the next guard stops the run.
- Trips emit a typed `*UsageLimitExceededError` (axis, used/limit, elapsed, `Partial` = latest assistant text, capped at 2000 runes) as stream content (`usage limit exceeded: …\n\nPartial result so far: …`) plus `done`, and record `usage_limit_exceeded` in the security log. `errors.Is(err, ErrUsageLimitExceeded)` / `errors.As` supported for embedders.
- Quota recording lives in `recordStreamUsage` beside the existing usage ledger, using the same agent attribution.

## Governance fail-closed fix point

`internal/governance/governance.go`: `Engine.LoadPolicy` now distinguishes the two failure classes, and `Engine.Evaluate` checks the recorded state before the unconfigured pass-through:

- Absent file (`os.ErrNotExist`): error returned, state cleared — documented no-ceiling (unmanaged installs unchanged).
- Present but unreadable/malformed/unsupported version: `loadFailed` set with the path and error; `Evaluate` denies every tool with `source=policy, rule=policy_load_failed` until a valid `LoadPolicy`/`SetPolicy` installs a policy (which clears the state). `PolicyLoadFailed()` exposes the state.

`PermissionService.loadManagedGovernance` (managed paths in `governance.ManagedPolicyPath`/`defaultManagedPaths`, unchanged) already routes through `LoadPolicy`, so the permission engine's governance-first gate now denies on corrupt managed policy without further changes there; the service only gained an injectable path (tests) and a `GovernancePolicyLoadFailed()` accessor. `reflect verify` already failed on a corrupt installed policy via `LoadLayer` and is unchanged.

## Mission Goals tie-in (G17, minimal)

Done with trivial wiring only: `cmd` maps settings into `mission.Config{PerWorkerMaxSteps, PerWorkerTokenBudget}` (applied to every worker session in `newWorkerSession` via `SetUsageLimits`) and `wall_clock_seconds` onto the existing `PerWorkerTimeout` context bound. No new mission goal semantics.

## Dependencies on parallel branches

Built against `main` APIs. `feat/permission-collapse` and `feat/classifier-auto` also touch permissions: this branch's only permission-adjacent touches are the two-line `managedPolicyPath` seam + accessor in `permission_service.go` and the `SetMaxBudgetUSD` sync in `permission_session_methods.go`; the fail-closed behaviour itself lives entirely in `governance.Engine`, so rebasing over either branch should be mechanical. The stream-loop edits are additive blocks at the existing budget check and iteration end.

## Verification

- `go build ./...` — clean. `go vet` on touched packages — clean. `gofmt -l` on touched files — clean.
- `go test ./internal/engine/ -run 'TestUsageLimit|TestQuota|TestStreamUsageLimits|TestStreamQuota|TestPermissionServiceCorrupt|TestBudget|…'`: per-axis trips (steps, tokens, wall-clock-short, tool calls, requests, cost), typed-error partial result, zero-config unlimited regression, quota 80%/100% alerts + persistence/dedupe, stream-loop token & step trips (no further LLM request after trip), corrupt-managed-policy deny through `PermissionService.CheckTool`.
- `go test ./internal/governance/`: present-but-corrupt deny, unsupported-version deny, absent-file pass-through (`unconfigured`), valid-reload clears fail-closed.
- `go test ./internal/config/`: `usage_limits` JSON round-trip, merge semantics, `usage_limits.*` setting keys, negative-value validation, project-settings strip.
- `go test ./cmd/ -run TestUsageLimitsFromSettingsUnification|TestApplyUsageLimitsToMissionConfig`: budget unification precedence and mission-config mapping.
- Full suites: `internal/engine/...`, `internal/config`, `internal/multiagent`, `cmd` — green (see commit message).

Out of scope / deferred: quota period windows (counters are cumulative; `Reset` is the host/manual lever), network quota alerts (local only by design), and policy delivery beyond the local managed file.
