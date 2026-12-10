# P0-5: Multi-agent coordination — pre-claim paths + wire family messenger

Status: Implemented (2026-12-10, branch `feat/path-preclaim`; tests pass — see Verification)
Source: report `reports/Top harness features for Reflect.md` P0-5 (lines ~269-280), decisions D6/D7, G14/G16 prerequisite. External inspiration: Claude/OpenHands per-agent cwd/worktree isolation, Deep Agents FS permissions. Audit: `research_notes/Top harness features for Reflect/reflect_audit.md` §6.

## Existing (verified before this change)

- `Mission.Run`/`runFeatureSet` (`internal/multiagent/mission.go`) reserved a feature's `FilesChanged` in the `PathReservationLedger` **after** the worker finished and discarded the reserve error (`_ = ...Reserve(...)`, old lines 341-350). Overlaps were only detectable afterwards via `DetectOverlaps`.
- `PathReservationLedger` (`path_reservation.go`) already provided all-or-nothing `Reserve(agentID, featureID, paths)` with conflict errors naming the holder, plus `Release`/`Holder`/`HeldBy`. Matching was exact-path only (no globs).
- `Feature` had no field for planner-declared paths, so there was nothing to pre-claim.
- `FamilyMessenger` (`family_messaging.go`): parent/child/sibling scoped delivery with per-destination pending caps and token-bucket rate limits. **Zero production callers** (grep: only its own tests).
- `MessageBus` (`messaging.go`): pub/sub channels, help/conflict/discovery reports, response/lock waiters, and a resource-lock API (`AcquireLock`/`TryLockFiles`) that duplicates `PathReservationLedger`. **Zero production callers** outside tests; its only production-shaped reference was the HUD "Message Bus" section (`cmd/hud_panel.go`), whose `RecentMessages` was never populated by any producer (`collectHUDData` never filled it). The daemon steer path does **not** use it (steering goes through `internal/engine` `StreamingQueue`, `internal/daemon/daemon.go` `handleSteer`).
- `docs/COMPETITIVE.md:70` claimed "family messenger + path reservations" as shipped — overstated for both mechanisms (audit §6).

## Decision

Adopt-host: **pre-claim or delete** — implemented as pre-claim + wire exactly one messenger.

- **Wire `FamilyMessenger`** into the mission worker lifecycle; **retire `MessageBus`** (delete `messaging.go` and its four test files, remove the HUD phantom section). Rationale from code: MessageBus is not used by daemon/steer or any other production path, and its lock facility duplicates the path ledger; FamilyMessenger's family scoping + pending caps + rate buckets are exactly the parent↔worker shape a mission needs, with no channel management.
- **Pre-claim before dispatch**: `Feature.DeclaredPaths` (paths/globs) are reserved sequentially, in feature order, in `runFeatureSet` before any worker goroutine launches. First claim wins; an overlapping later feature is marked `FeatureBlocked` with `BlockedReason` set to the reserve error, persisted, and notified to the parent — never dispatched, never silently logged. Features with no declared paths keep legacy behaviour. Claims are held until the wave joins (`wg.Wait`), then released so later waves can claim the same paths sequentially.
- **Globs**: ledger conflict detection now matches globs (`path.Match`): glob-vs-concrete both directions, and glob-vs-glob conservatively when static directory prefixes overlap (safe-side deny → replan). Exact-path semantics and error format for plain paths are unchanged.
- **Post-completion backstop kept**: actual `FilesChanged` are still reserved at completion, but a conflict now surfaces as `Feature.OverlapWarning` (persisted + parent message) instead of a discarded error. `DetectOverlaps` remains the merge-time backstop. `FeatureBlocked` counts against mission completion, fails wave joins in `RunWaves`, and makes `reflect mission` exit non-zero (`cmd/mission.go`).
- **Messenger lifecycle** (`mission_messenger.go`): parent→worker `dispatch:` (with declared paths), worker→parent `started:` / `complete:` / `failed:` / `blocked:` / `conflict:`. Sends are best-effort under the messenger's existing pending caps/rate limits; mission-sized buckets (pending 64, burst 16, refill 5/s per destination) because every worker reports to the one parent destination. `Config.Messenger` allows injection; `cmd/mission.go` constructs it (production caller), and the mission creates a default when none is injected. `Mission.ReceiveParentMessages()` drains the parent inbox; `cmd/mission.go` prints the drained notices after a run.
- **Planner source**: `planWithLLM`/`parseFeatures` (`cmd/mission.go`) now ask for and parse optional `declared_paths`. Task-graph features (`--from-tasks`) declare none and keep legacy behaviour.
- **Docs**: `COMPETITIVE.md:70` now accurately says family messenger (worker lifecycle) + pre-claim path reservations. No claim was deleted because both are now wired.

## Verification

- `go build ./...` — pass.
- `go test ./internal/multiagent/...` — pass (includes new `preclaim_messenger_test.go` and ledger glob tests).
- `go test ./cmd/` — pass (HUD tests updated for the removed Message Bus section; new `TestParseFeatures_JSONDeclaredPaths`).
- New tests: overlapping glob/concrete declarations → second feature `FeatureBlocked` before dispatch (worker never called) with holder named in `BlockedReason`; disjoint declared paths + undeclared feature all run; undeclared same-file touch → exactly one `OverlapWarning` and `DetectOverlaps` still reports the pair; parent receives `started`/`complete` per worker and workers receive `dispatch`; blocked worker's `blocked:` notice reaches the parent; `-race` clean on the new tests.
- Grep audit (also encoded as `TestProductionBusAudit`): `NewFamilyMessenger` has a production caller in `cmd/` (`cmd/mission.go:114`, plus the mission-internal default in `mission_messenger.go`); `NewMessageBus`/`MessageBus` have no remaining references in non-test Go code.
- `gofmt -l` clean on touched packages; `go vet` clean.

## Out of scope / follow-ups

- Auto-replanning is not implemented: a blocked feature needs the planner/operator to re-declare disjoint paths (or a later sequential wave) — the block is surfaced, persisted, and exits non-zero rather than silently proceeding.
- Task-graph (`--from-tasks`) features do not yet carry declared paths.
- Sibling-to-sibling worker messaging is registered in the family graph but workers currently only exchange parent↔child lifecycle notices.
