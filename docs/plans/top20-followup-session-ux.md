# Follow-up: session UX wiring for /tree, /clone, and follow-up drain (G09/G10)

*Status:* Implemented (see Verification at the end; flipped only after tests pass)
*Source:* `docs/plans/top20-p1-session-events.md` — G10 deferred the two-line
`cmd/` wiring for `/tree`/`/clone` because a parallel agent owned `cmd/`
(lines ~156-161, ~187-195), and G09 defined the follow-up ordering contract
("follow-ups stay queued until run end", lines ~131-143) but left live host
consumption of `PromptQueue` out of scope.
*Branch:* `feat/session-ux-finish` (base `main` @ `ead63a6d`).

## Existing (audit evidence, gathered before any change)

### G10 — session-layer APIs ready, host commands missing

- `internal/session/tree.go` already provides the whole tree surface:
  `ActiveLeaf` (`:16-18`, the head under its tree name), `Leaves`,
  `BranchSummary(nodeID)`, and a deterministic `RenderTree` (`:117-167`)
  that marks the active head with `" *"` and renders an empty graph as
  `"(empty tree)"`. Pinned by `internal/session/tree_test.go`.
- `CloneSession(id, newID)` (`internal/session/branch.go:331-357`) copies a
  whole session to a new ID (generated when empty), stamps
  `ParentSessionID` + a `clone of …` `BranchSummary`, restamps the name,
  and rejects a destination equal to the source or an invalid ID. Pinned
  by `TestCloneSessionCopiesAndStampsLineage`.
- Host side: `/fork` exists as a session-delegate (`cmd/chat_subcommand_simple.go`
  `sessionDelegates` → `handleSessionCommand` case `/fork` in
  `cmd/chat_commands_session.go`), `/branches` exists as its own subcommand
  (`cmd/chat_subcommand_branches.go`) but prints only the head id. `/tree`
  and `/clone` appear nowhere in `cmd/` or in the built-in catalog
  (`internal/features/commands/catalog.go`); `validateChatCommandComposition`
  requires every catalogued built-in to have a registered handler, and
  `slashCommands()` derives from the catalog, so a new command needs both a
  catalog entry and a registry handler to be real.
- `CloneSession` loads its source **from disk**, so the host must persist the
  live session first — the `/fork` generation-storage path already does
  exactly this (`sessionfeature.Save(m.sessionSnapshot())` before forking).

### G09 — follow-up lane defined, no host consumer

- `Session.FollowUp` (`internal/engine/queue_modes.go:43-58`) records a
  follow-up on **both** lanes (SteeringQueue `follow_up` + PromptQueue
  `follow_up`); `Session.DrainFollowUps` (`:81-102`) drains the PromptQueue
  lane via `DrainMode(QueueFollowUp)` as the authoritative copy and drops
  the steering-lane copies so delivery is exactly-once.
- Grep found **no caller** of `DrainFollowUps`/`DrainMode(QueueFollowUp)` in
  `cmd/` — follow-ups queued mid-run were never delivered by the TUI host.
- A clean seam does exist: `handleStreamDone`
  (`cmd/chat_update_stream.go:202-295`) is the single run-end handler. It
  already reclaims unconsumed steering into the deferred `messageQueue`
  (`reclaimUnconsumedSteering`, `cmd/chat_submit.go:185-202`) and then
  auto-submits the queue head as the next turn. The stream-error path
  (`cmd/chat_update.go` `streamErrMsg`) does the same reclaim without
  auto-submitting. Both are one-call insertion points.

## Decision

### `/tree` and `/clone` (mirroring `/fork`)

- New cases in `handleSessionCommand` (`cmd/chat_commands_session.go`),
  registered as session-delegates like `/fork`, plus `/tree` and `/clone`
  entries in `BuiltInDescriptions` and the `Memory` category in
  `internal/features/commands/catalog.go` (required for completion/help
  parity and for `TestBuiltInCommandsHaveHandlers`).
- `/tree` is read-only: it renders `Graph().RenderTree()` verbatim and
  appends one `Active leaf: <BranchSummary>` line from `ActiveLeaf()`.
  No graph attached → informational "No conversation tree (DAG not
  active)." (same posture as `/branches`); empty graph →
  `"(empty tree)"` with no active-leaf line; render errors surface as an
  error message. It never switches branches.
- `/clone [new-session-id]` persists the live session first
  (`saveSession()`, a no-op for empty sessions), then calls
  `session.CloneSession`. The report names the clone, its parent linkage,
  and the `/resume <id>` needed to switch — the live session is **not**
  switched (same contract as the `/fork` generation path). Usage errors
  (extra args), an empty current session ID, a destination equal to the
  source, an invalid destination ID, and an unsaved source all surface as
  error messages; nothing is created on failure.
- Known limits, inherited from the session layer and `/branches` posture:
  `/tree` only renders the graph attached to the live engine session (it
  does not reopen a persisted graph for a session loaded without one), and
  `/clone` copies messages/events via `ForkSnapshotAs` — the conversation
  graph file is not cloned. Both are session-layer behaviours, not host
  inventions; changing them belongs in `internal/session`, not here.

### Follow-up drain at run end (clean seam taken)

- `drainFollowUpsAtRunEnd` (`cmd/chat_submit.go`) calls
  `Session.DrainFollowUps()` and enqueues each result on the deferred
  `messageQueue`. It runs **before** `reclaimUnconsumedSteering` at both
  run-end sites: `handleStreamDone` (which then auto-submits the queue
  head, delivering the first follow-up as the next turn) and the
  `streamErrMsg` handler (which queues without auto-submitting, matching
  the existing reclaim-on-error contract).
- Ordering is load-bearing and pinned by test: drain-first removes the
  steering-lane `follow_up` copies, so the reclaim's drain-all cannot
  deliver a follow-up twice. Legacy zero-mode steering is unaffected
  (`DrainFollowUp` matches only the effective `follow_up` mode).
- `REFLECT_QUEUE_MODES=0` keeps legacy behaviour: the host drain is skipped
  and the reclaim drain-all surfaces the steering-lane copy as before.
- Cancelled runs inherit the pre-existing deferred-queue semantics (the
  auto-submit block in `handleStreamDone` is not gated on cancellation for
  any queued source); this change does not alter that.
- Still no TUI *producer* of follow-ups: nothing in `cmd/` calls
  `Session.FollowUp` yet (daemon/host APIs own that seam). This change is
  the consumption half — the ordering contract now holds end-to-end for any
  host that queues follow-ups on the session.

### Out of scope

- No session-layer changes; `RenderTree`/`ActiveLeaf`/`CloneSession` are
  consumed as shipped by the P1 change.
- No `/branches` upgrade to use `Leaves()` summaries — noted as a possible
  follow-up, not required by the deferred wiring.

## Verification

Run on `feat/session-ux-finish` after implementation:

- `go build ./...` — clean.
- `go test ./cmd/ -run 'TestTree|TestClone|TestStreamDoneDrainsFollowUps|TestStreamDoneFollowUp|TestStreamErrorQueuesFollowUps|TestStreamDoneFollowUpsLegacy' -v`
  — pass: registration, active-leaf rendering (exactly one `" *"` marker +
  the named active-leaf line), no-graph and empty-graph cases, clone with
  named and generated IDs (parent linkage, branch summary, message copy,
  source untouched, live session not switched), four clone error cases
  (extra args, destination = source, invalid ID, unsaved empty session),
  follow-up drain at stream-done (exactly-once, FIFO), follow-up+steering
  ordering without duplication, error-path queueing without auto-submit,
  and the `REFLECT_QUEUE_MODES=0` legacy path.
- `go test ./internal/session/... ./internal/features/commands/` — pass
  (catalog consistency: `ValidateBuiltIns`, handler coverage).
- `go test ./cmd/ -count=1` — pass (full package, including the steering,
  multiturn, and fork suites adjacent to the touched seams).
- `gofmt` applied to all touched files; `git diff` limited to
  `cmd/chat_commands_session.go`, `cmd/chat_subcommand_simple.go`,
  `cmd/chat_submit.go`, `cmd/chat_update.go`, `cmd/chat_update_stream.go`,
  `internal/features/commands/catalog.go`, the new test file, and this doc.
