# Top20 improve9 batch D — candidates 6, 7, 8 (audit10)

Base: main @ 7ead65f0. Branch `feat/improve9-batch-d`.
Scope source: `/tmp/opencode/top20-audit10.md` candidates 6 (dead-export
hygiene II), 7 (ATIF `--session` token splits), 8 (daemon shutdown closes
shared MCP/LSP caches).

Rule applied throughout Item 1: delete only when grep shows **zero
production callers** and **no live external surface** (`sdk/`, `harness/`,
`examples/` checked — zero hits for every symbol below). Test-only callers
are deleted or trimmed with the symbol. The compiler (`go build ./...`)
is the final proof.

---

## Item 1 — Hygiene bundle II

### Per-item verdict table

| Symbol / cluster | Prod callers | Tests | sdk/harness | Verdict |
| --- | --- | --- | --- | --- |
| `config.LoadAgentDir` (`internal/config/config.go:33`) | none (def + doc only) | 2 funcs in `config_test.go` | none | **Delete** func + its 2 tests |
| `config.FormatInstructionInspector` (`instructions.go:498`) | none; live renderer is `FormatInstructionInventory` (`inspector.go:186`, used by `cmd/chat_subcommand_context.go:64`) | 1 func | none | **Delete** func + test. Helpers `instructionInspectorLine`/`loadedInstructionFlags` **kept** — live `inspector.go` uses them |
| `verifyloop.RunLoop` + `LoopResult` (`verifyloop.go:414,426`) | none; engine drives `Cycle.Observe` directly | 2 funcs (`TestLintFailsThenPassesWithinCap`, `TestCapExceededStopsLoop`) + helpers `writeStatefulLintScript`/`counterValue` used only there | none | **Delete** both + tests + orphaned helpers. `Cycle.exhaust` kept (prod `Observe` paths use it) |
| `review.Critic.BuildPrompt` (`critic.go:74`) | none (other `BuildPrompt`s are unrelated: compact, io, features/review) | part of `TestCritic_BuildPromptAndParseVerdict` | none | **Delete** method + `truncateForPrompt` wrapper (sole caller was `BuildPrompt`; toolsafety import goes with it) + BuildPrompt test assertions. `ParseVerdict` **kept** (critic parser half; candidate 3 decides wiring) |
| `LifecycleService.SetAgentsAccum` (`lifecycle_service.go:274`) | none; used twin `SetAgentsAccumulator` (`:294`) has callers `session.go:358,394,1268`, `cmd/harness_ssh.go:144` | none | none | **Delete duplicate**, keep `SetAgentsAccumulator` |
| `tool.AuditEntry.LinesChanged` (`audit.go:22`) | **never populated**: sole writer `recordFileAudit` (`audit.go:163-181`) sets only Tool/Action/Path/BytesWritten (its own comment says so); rendered at `:218-220` behind `> 0` | none reference the field/`lines_changed` key in tool tests | none | **Delete field + rendering**. Old JSONL lines with `lines_changed` still unmarshal (unknown keys ignored). NB: `safety.RiskContext.LinesChanged` (`risk_assessor.go:43`) is a *different* type — untouched |
| teach/trajectory fields (`lifecycle_service.go:80-81,302-305`) | `Teach()`/`Trajectory()`/`SetTeach`/`SetTrajectory`: no consumers anywhere. `TrajectoryDistiller` (`internal/engine/trajectory.go`, 230 lines) reachable only via the never-called setter | `trajectory_test.go` (2 funcs); `teach_test.go` | none | **Delete** fields, 4 accessors, `TeachConfig` type, `trajectory.go`+test. `TeachPromptAugment` **kept** (prod caller `cmd/options.go:478`). `FormatTeachingMoment`: test-only, zero prod — **delete** with its tests (same dead cluster). Stale `Trajectory` mentions in `session.go` field-mapping comment removed |
| errs grouper/learner (`error_grouper.go` 280 + `error_learning.go` 361 lines) | none: `NewErrorGrouper`/`NewErrorLearner` test-only (21/20 test refs, 0 prod); `ErrorGroup`/`LearnedPattern` confined to those files; `error_recovery.go` does not reference them | both test files deleted with code | none | **Delete both files + tests.** Package stays live via `errs.ErrorRecovery` (`integration.go:239`). `RegisterStrategy`/`BuildRecoveryPrompt` in `error_recovery.go` **kept** — they belong to the live `ErrorRecovery` surface, not the grouper/learner cluster named in the brief |
| `cost.CostOptimizer` (`cost_optimizer.go`, 603 lines) | none: `NewCostOptimizer` definition-only (23 test refs); `RequestCost`/`ModelPrice`/cost-`Recommendation` confined to that file; `cmd/cost` uses `analytics.Analyze` | `cost_optimizer_test.go` deleted with code | none | **Delete file + test** |
| Minor (candidate-6 scope): `LifecycleService.ToggleVerbose` + `Verbose()` + `verbose` field | zero refs anywhere (all three) | none | none | **Delete cluster** |
| Minor: `tool.MCPTool.RemoteName` (`mcp_tool.go:222`) | zero refs; `remoteName` field itself is live (`:253,316`) | none | none | **Delete getter only** |
| Minor: `tool.PromptQueueState.SortByCreatedAt` (`prompt_queue.go:189`) | zero refs; its `sort` import is used nowhere else in the file | none | none | **Delete func + `sort` import** |
| Minor: `PersistenceService.LastCompletionTokens` getter (`persistence_service.go:574`) | zero callers; field still maintained by `SetTokenUsage` and symmetric `LastPromptTokens()` is live (`cmd/chat_status.go:70`) | none | none | **Delete getter only** |
| Minor: `PersistenceService.SetOnCompaction` (`:621`) | setter zero callers; getter's only consumer `context_compaction.go:91` (`notifyCompaction`) can therefore never fire; `OnCompaction` type defined `context_compaction.go:26` | none | none | **Delete setter+getter+field+type+dead branch** (`notifyCompaction` keeps `saveCompactionCheckpoint`) |

### Notes

- Historical plan docs mentioning deleted symbols are records, not live
  docs — left untouched. Live docs checked for stale claims (see
  implementation commit).
- No `sdk/` consumer for any deleted symbol: `sdk/` is a client/events
  surface and does not import `internal/engine/cost`, `.../errs`,
  `verifyloop`, or `engine/review` (grep-verified).

---

## Item 2 — ATIF `--session` token splits persisted (candidate 7)

Today only `spent_usd` is persisted (`session.Session.SpentUSD`, meta key
`spent_usd` written `session.go:207`, read `:497` + `:784`), so
`reflect eval export --session` (`cmd/eval_atif.go:118-139`) emits null
`total_prompt_tokens`/`total_completion_tokens`/`total_cached_tokens`.

### Design (mirror the SpentUSD pattern exactly)

- `session.Session`: additive omitempty fields `PromptTokens`,
  `CompletionTokens`, `CacheReadTokens`, `CacheWriteTokens`
  (json `prompt_tokens`, `completion_tokens`, `cache_read_tokens`,
  `cache_write_tokens`). JSON tags also cover the sqlite
  (`json.Marshal(meta)` header struct copy) and generation
  (`json.Marshal(s)` payload) backends with no extra code.
- JSONL meta: write keys beside `spent_usd` when `> 0`; read them at both
  meta readers (WAL recovery `:497` site and main load `:784` site) via
  one small helper.
- Live→record sync sites (the three audit sites, plus the
  `features/session` Snapshot seam they share with the TUI/REPL save
  paths — without those two, CLI saves would skip splits):
  1. `internal/daemon/daemon.go` `persistDaemonSession` (`:1709`)
  2. `internal/acp/workspace.go` `persist()` (`:140`)
  3. `cmd/exec_session.go` `persistExecSession` (`:136`)
  4. `internal/features/session`: `Snapshot` gains the four fields;
     `Persistent()` maps them; `Save()` merges with `max()` beside
     `SpentUSD` (`service.go:80`) and counts them in `changed`.
     Populated by `cmd/chat_commands_session.go` `sessionSnapshot()` and
     `cmd/chat_print.go` `saveRelaySession()`.
  5. `internal/session/branch.go` fork literals (`:45,107,298`) copy the
     four fields from the original, beside `SpentUSD`.
  All sites read `sess.CostValue().Snapshot()` (race-free, already the
  evalloop pattern at `features/evalloop/session.go:144`).
- Restore seeding (symmetry with `RestoreSpendUSD`, prevents resumed
  sessions re-saving smaller splits): new
  `cost.Cost.RestoreTokenCounts` + `engine.Session.RestoreTokenCounts`,
  called beside every `RestoreSpendUSD` site — `cmd/chat.go:113`,
  `cmd/exec_session.go:126`, `internal/acp/server.go:563`,
  `internal/daemon/daemon.go:997`, and the ACP workspace-move
  `internal/acp/workspace.go:183` (seeds the fresh `next` session from
  the live predecessor).
- Consumption (`cmd/eval_atif.go` `--session`): set
  `ConvertOptions.PromptTokens/CompletionTokens` when `> 0`; cached
  follows the evalloop trial mapping (`trial.go:281-294`) exactly —
  `CachedTokens` (cache-read) only when `0 < cached <= prompt` (or
  prompt unknown), otherwise `extra["reflect_cached_tokens"]`;
  cache-write → `extra["reflect_cache_write_tokens"]`.
- Backward compat: old sessions without the keys load with zero splits →
  export identical to today (`CostUSD` only, splits null). No format
  version bump (additive omitempty, `spent_usd` precedent).

### Tests

- `internal/session`: save/load round-trip with splits on the JSONL
  backend asserts the four fields survive (meta keys), and a legacy
  fixture without keys loads zero.
- `cmd`: `eval export --session` on a persisted session with splits
  asserts ATIF `FinalMetrics` prompt/completion/cached + `extra`
  cache-write; legacy session without splits asserts null splits
  (combined-only export unchanged).

---

## Item 3 — Daemon shutdown closes shared caches (candidate 8)

improve8-A moved MCP connections (`tool.connectedMCPServers`,
`mcp_tool.go:59`) and LSP managers (`lsp.sharedManagers`,
`shared_manager.go:25`) to process-wide caches with no close-all path.
Daemon `Stop` (`daemon.go:491-516`) closes neither.

### Design

- `tool.CloseAllMCPServers() error` (`mcp_tool.go`, beside the registry):
  under `connectedMCPServers.Lock` snapshot the map and install a fresh
  empty one (same discipline as `registerMCPServer` — never close under
  the lock); dedupe by client; close concurrently outside the lock;
  wait bounded (a wedged websocket `writeFrame` must not hang daemon
  shutdown — concrete stdio `Close` is internally bounded ~5s+kill,
  HTTP is a no-op); return first error. Idempotent: second call sees an
  empty registry. Tools bound to closed servers fail closed; the next
  load reconnects (Alive fast-path, batch-A rule 3) — documented on the
  function.
- `lsp.CloseSharedManagers() error` (`shared_manager.go`): snapshot +
  clear `byDir` under lock, close each outside the lock
  (`LSPManager.Close` at `manager.go:251` is already idempotent via
  atomic swap), return first error. Idempotent.
- Wiring (`daemon.Server.Stop`): after `s.server.Shutdown(ctx)` drains
  in-flight requests (so live tool calls are not cut mid-flight), call
  both; errors are `slog.Error`-logged, never returned (shutdown-path
  only; the `Shutdown` error remains the return value). Runs even when
  `Shutdown` itself errors (expired ctx) — the daemon is stopping either
  way. The ACP server process has its own lifetime and is out of scope
  (brief is daemon-only).

### Tests

- `internal/tool`: fake registered client closed + registry empty +
  second call no-op; real helper child (batch-A harness) PID dead after
  `CloseAllMCPServers`.
- `internal/lsp`: manager `closed` after `CloseSharedManagers`, cache
  cleared (fresh pointer), idempotent second call.
- `internal/daemon`: helper-process MCP child + a shared LSP manager;
  `srv.Stop` → child PID dead, LSP `Execute` returns
  `ErrManagerClosed`, reload spawns a new child.

---

## Verification

- `gofmt -l` clean on touched files; `go build ./...`.
- Suites: `internal/config`, `internal/verifyloop`,
  `internal/engine/review`, `internal/engine` (lifecycle/teach/
  trajectory/persistence fallout), `internal/engine/errs`,
  `internal/engine/cost`, `internal/tool`, `internal/session`,
  `internal/features/session`, `internal/lsp`, `internal/daemon`,
  `internal/acp`, `cmd`.

## Results (implemented)

- Item 1: every table row deleted as marked (−3,475 lines incl. tests
  across 43 files at commit time; post-deletion grep = 0 hits for every
  removed symbol in `*.go`). `go build ./...` clean.
- Item 2: splits persist on all three backends (JSONL meta keys +
  sqlite/generations struct tags), sync at daemon/ACP/exec +
  features-session Snapshot seam, restore-seeded at all five
  `RestoreSpendUSD` sites, consumed by `eval export --session` with
  the evalloop-trial cache mapping. Legacy sessions export unchanged.
- Item 3: `tool.CloseAllMCPServers` (concurrent, 15s bound) +
  `lsp.CloseSharedManagers`, both called from daemon `Stop` after
  `Shutdown` drains, errors logged not returned.
- Tests added: `internal/session/token_splits_test.go` (meta
  round-trip, sqlite+generations backends, legacy-zero),
  `cmd/eval_atif_test.go` (splits export + legacy null export),
  `internal/tool/mcp_closeall_test.go` (fake close counts + error
  propagation + helper-child PID death),
  `internal/lsp/shared_manager_test.go` (closed flag +
  `ErrManagerClosed` + fresh pointer), `internal/daemon/
  daemon_stop_shared_test.go` (Stop kills helper child + closes LSP
  manager + reload respawns).
- Suites green: config, verifyloop, engine (+all subpackages),
  tool, session, features/session, lsp, daemon, acp, cmd, atif,
  features/evalloop, mcp, sdk. New concurrency paths pass under
  `-race`. `gofmt` clean on all touched files. `golangci-lint` on
  touched trees reports one pre-existing gosec G101 in untouched
  `cmd/media_backends.go` (env-var name), not introduced here.
