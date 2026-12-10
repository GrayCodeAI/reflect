# Top20 improve batch C — mission quota attribution + TUI follow-up producer

*Status:* Implemented (see Verification at the end)
*Source:* `/tmp/opencode/top20-audit3.md` candidates 5 and 6.
*Branch:* `feat/improve-batch-c` (base `main` @ `a48f1d9d`).

## Existing (audit evidence, verified before any change)

### Item 1 — mission workers never charged the project quota

- `cmd/mission.go` `applyUsageLimitsToMissionConfig` mapped only the hard
  per-worker axes (steps, token budget) and wall-clock into
  `mission.Config`; the project/agent quota axes and `QuotaWindow` were
  dropped, so worker sessions never installed a quota store at all.
- `internal/multiagent/worker.go` `newWorkerSession` installed hard axes
  only (`MaxSteps`/`TokenBudget`).
- `internal/engine/stream_usage.go` `recordStreamUsage` keys the persisted
  project counter by `Session.WorkingDir()`. For a mission worker that is
  the per-feature ephemeral worktree (`worker.go` creates it with
  `createWorktree` and deletes it on return), so even with a store
  installed spend would fragment across dead keys and never accrue to the
  real project.

### Item 2 — follow-up consumer shipped, no TUI producer

- `Session.FollowUp` (`internal/engine/queue_modes.go`) records a typed
  `follow_up` on both lanes; `Session.DrainFollowUps` drains the
  PromptQueue copy as authoritative and drops the steering-lane copies,
  so delivery is exactly-once.
- The TUI host drain exists: `drainFollowUpsAtRunEnd` (`cmd/chat_submit.go`)
  runs before `reclaimUnconsumedSteering` at stream-done/error, delivering
  follow-ups as deferred turns. Pinned by
  `TestStreamDoneDrainsFollowUpsAtRunEnd` and friends.
- Grep found zero `cmd/` callers of `Session.FollowUp`: no user gesture
  could queue a follow-up. Worse, text submitted while `waiting` is
  intercepted in `cmd/chat_update.go` and steered mid-run, so a typed
  `/follow-up ...` never even reached the slash dispatcher.

## Decision

### Item 1 — canonical quota project key on `UsageAttribution`

Attribution key design (the load-bearing choice):

- `engine.UsageAttribution` gains two fields:
  - `QuotaProjectKey` — the canonical project key for the per-project
    quota counter. Empty means "key by `WorkingDir()`" (today's behaviour
    for every non-mission session, untouched).
  - `WorktreePath` — secondary metadata only: the ephemeral worktree the
    session ran in. It is stamped onto usage-ledger records (additive
    `worktree_path`, schema v1 stays) and is **never** used as a quota
    key. The quota-store schema (`quotaFile` counters keyed by scope+key)
    has no metadata slot, so it does not support per-worktree secondary
    quota attribution cleanly; recording a second counter for the
    worktree would re-fragment the totals this change fixes. Per-feature
    attribution already exists cleanly in the quota *agent* scope
    (`worker:<feature>` / `validator:<feature>` from `SubagentID`) and in
    the ledger's `subagent_id`/`mission_id`.
- `usage.Record` gains additive `project_key` / `worktree_path`
  (omitempty, same precedent as `TaskType`/`SubagentID`/`MissionID`):
  mission-worker generations carry `project_key=<canonical repo>` and
  `worktree_path=<ephemeral wt>`; main-session records are byte-identical
  to before (both fields omitted).
- Canonical key definition: `engine.CanonicalQuotaProjectKey(dir)` =
  absolute, cleaned `dir`, empty stays empty. No symlink or git-toplevel
  discovery: the mission's `Config.RepoDir` *is* the source repo root the
  orchestrator already runs `git worktree add` in (cmd sets it to the
  invocation cwd), and discovering a toplevel would diverge from the
  interactive session's `WorkingDir()` key when both run from a subdir.
  Absolute+clean makes the common case (`RepoDir` == interactive cwd)
  land on exactly the same key as the main session, so interactive and
  mission spend aggregate into one project counter.
- `recordStreamUsage` quota block: project key = `QuotaProjectKey` when
  set, else `WorkingDir()` (unchanged fallback). Hard per-run axes are
  not touched anywhere in this item.

Mapping and installation:

- `mission.Config` gains per-worker quota fields mirroring the existing
  hard-axis names: `PerWorkerProjectTokenQuota`,
  `PerWorkerProjectCostQuotaUSD`, `PerWorkerAgentTokenQuota`,
  `PerWorkerAgentCostQuotaUSD`, `PerWorkerQuotaWindow`, plus
  `QuotaProjectKey` (explicit override, hosts/tests) and `QuotaPath`
  (engine quota-file override, hosts/tests only, same contract as
  `engine.UsageLimits.QuotaPath`).
- `applyUsageLimitsToMissionConfig` (cmd) additionally maps the
  project/agent quota axes and the window from settings. Window-only
  settings still enable nothing (the engine `QuotaEnabled` gate).
  Canonicalisation itself stays in multiagent: cmd mapping does not
  stamp `QuotaProjectKey`.
- `newWorkerSession` builds the full `engine.UsageLimits` (hard axes
  unchanged, plus quota axes/window/path) and installs it when either
  hard or quota limits are enabled (`HardEnabled() || QuotaEnabled()`).
  A quota-only mission config now installs the quota store on workers;
  a window alone installs nothing, matching engine semantics.
- Worker/validator attribution is built by one helper,
  `workerUsageAttribution(cfg, subagentID, workDir)`: canonical key =
  explicit `cfg.QuotaProjectKey`, else canonicalised `cfg.RepoDir`,
  else empty (legacy `WorkingDir()` keying for configs built without a
  repo dir); `WorktreePath` = the worker's worktree.
- `SubSession` inherits `QuotaProjectKey`/`WorktreePath` alongside
  MissionID (a `SubSession` keeps the parent's working dir by default);
  the agent-spawn site overwrites attribution with its own
  `SubagentID` and now also propagates `QuotaProjectKey` (canonical is
  load-bearing for a child the spawn site moves into an isolated
  worktree) but deliberately not `WorktreePath` (the child's worktree
  differs from the parent's; empty metadata is honest).

Double-counting: each generation is recorded exactly once, by the
session that ran it. Planning/PRD sessions already charge the repo via
their own installed quota store keyed by their working dir (= RepoDir);
workers now charge the same canonical key instead of their worktree.
Nothing records worker usage twice, and the parent never re-records it.

### Item 2 — `/follow-up` producer (command + Alt+Enter)

Producer UX (one shared helper, `queueFollowUpText` in `cmd/chat_submit.go`,
so all three gestures behave identically):

| Gesture | State | Behaviour |
| --- | --- | --- |
| `/follow-up <text>` | run active (`waiting`) | `Session.FollowUp(text)`; status line "Follow-up queued for after this run". Delivered once by the existing run-end drain; never spliced mid-run, never steered. |
| `/follow-up <text>` | idle | Behaves like a normal prompt: the text goes through the regular `submitUserMessage` path (mentions, hints, session-ready checks) and starts a run now. A follow-up queued while idle would strand until some future run ended. |
| `/follow-up` (no text) | any | Usage error message; nothing queued or submitted. |
| Alt+Enter on typed text | run active | Same as `/follow-up <text>` with the input as the text. |
| Alt+Enter | idle | Unchanged: falls through to the existing `KeyEnter` submit (normal prompt). |
| any of the above | `REFLECT_QUEUE_MODES=0` | Legacy fallback below. |

- Typed `/follow-up` while waiting is intercepted in the waiting-Enter
  branch of `cmd/chat_update.go` *before* steering: without the intercept
  the text would be spliced into the live run as steering, which is
  precisely what follow-up must not do. The slash handler itself also
  checks `m.waiting`, so programmatic dispatch (command palette, loop
  ticks) queues correctly too. Catalog entry in
  `internal/features/commands/catalog.go` + registered handler in
  `cmd/chat_subcommand_followup.go` (composition requires both).
- `/keybindings` help gains the Alt+Enter line.
- Exactly-once: the producer only calls `Session.FollowUp`; delivery is
  exclusively the shipped run-end drain (`DrainFollowUps` before
  steering reclaim). Steering a normal Enter while waiting is untouched
  and cannot duplicate a follow-up (existing ordering tests pin this).

Legacy mode (`REFLECT_QUEUE_MODES=0`): typed lanes are off — the engine
loop drain-alls the steering queue between batches, so a
`Session.FollowUp` call would splice the follow-up **mid-run** and strand
its PromptQueue copy. The producer therefore does not call
`Session.FollowUp` in legacy mode; it enqueues on the TUI deferred
`messageQueue` instead, which the stream-done path delivers as the next
turn exactly once, and the status line explains the legacy semantics
("legacy queue modes … runs as the next turn, not spliced mid-run").
Idle `/follow-up` in legacy mode is a normal submit, same as typed mode.

### Out of scope

- No change to hard per-worker limits (steps/tokens/wall-clock), quota
  alert thresholds, quota-store schema, or engine steering/follow-up
  lane semantics.
- No git-toplevel discovery for the canonical key (see above) and no
  change to non-mission `WorkingDir()` keying.
- No daemon/ACP producer; the TUI command + keybinding are the shipped
  gestures.

## Verification

Run on `feat/improve-batch-c` after implementation:

- `go build ./...` — clean.
- `go test ./internal/engine/ ./internal/multiagent/ ./internal/usage/ ./internal/features/commands/ -count=1`
  — pass. New pins: `TestWorkerQuotaChargesCanonicalProjectNotWorktree`
  (two worktree sessions charge one canonical counter — 650 tokens /
  2 requests — no per-worktree counter exists, per-feature agent
  counters and ledger `project_key`/`worktree_path` metadata intact),
  `TestNonMissionQuotaStillKeysByWorkingDir` (untouched fallback, ledger
  gains no quota metadata), `TestCanonicalQuotaProjectKey`,
  `TestSubSessionInheritsQuotaAttribution`,
  `TestWorkerUsageAttributionUsesCanonicalRepoKey`,
  `TestNewWorkerSessionInstallsQuotaLimits`,
  `TestWorkerSessionQuotaOnlyChargesCanonicalProject` (quota-only worker
  session streams through the mock client and charges the canonical repo
  counter in the configured quota file),
  `TestNewWorkerSessionWithoutQuotaConfigInstallsNothing` (zero config
  and window-only install nothing; hard-axes-only unchanged).
- `go test ./cmd/ -count=1` — pass (full package). New pins:
  `TestFollowUpCommandQueuesDuringRunAndDeliversOnceAtRunEnd`,
  `TestFollowUpTypedWhileWaitingIsNotSteered`,
  `TestFollowUpAltEnterQueuesWhileWaiting`,
  `TestFollowUpCommandIdleSubmitsNormally`,
  `TestFollowUpAltEnterIdleSubmitsNormally`,
  `TestFollowUpCommandEmptyShowsUsage`,
  `TestFollowUpCommandLegacyModeQueuesDeferred` (REFLECT_QUEUE_MODES=0 →
  deferred queue + legacy status line, delivered once at run end),
  `TestParseFollowUpCommand`, `TestFollowUpRegisteredInCatalog`, plus the
  extended `TestApplyUsageLimitsToMissionConfig` (quota axes/window
  mapping, window-only maps no axes) and the pre-existing follow-up
  drain/steering ordering suites.
- `gofmt -l` over `cmd/` and `internal/` — clean; `go vet` on touched
  packages — clean.
