# Top20 improve4 batch C: hunk reject-all + daemon follow-up producer

Base: `main` @ c99bc5a4. Branch: `feat/improve4-batch-c`.
Source: `/tmp/opencode/top20-audit5.md` candidates 6 (hunk picker
reject-all) and 7 (daemon follow-up producer + enqueue-lane drain).

## Item 1 — Hunk picker reject-all (whole-turn baseline restore)

### Wiring

`Tracker.RestoreBaseline` (`internal/hunkreview/hunkreview.go`) had zero
production callers; the picker offered `a`/`A`/`r` but no reject-all, so
undoing a bad turn meant pressing `r` per hunk. The picker now has `R`:

- First `R` arms an inline confirm in the status line
  (`reject all N hunks and restore the turn baseline? R/Enter/y confirms,
  Esc/n/q cancels`). While armed, other keys are swallowed so navigation
  cannot slip past the destructive action. Esc/q/n cancel.
- Confirming calls `Tracker.RestoreBaseline` for the turn's agent files,
  then `Refresh()`. Restore is baseline-scoped: agent-created files are
  deleted, edited files return to their pre-agent baseline, and user
  edits made *before* the agent touched the file are part of that
  baseline and therefore preserved (the same guarantee `RejectHunk`
  relies on). A partial failure (e.g. a file whose baseline was skipped
  at capture for size/symlink) is surfaced verbatim in `p.status` from
  `RestoreBaseline`'s error — reported, never guessed at — and the
  picker stays open showing the remaining hunks.
- `A` accept-all stays single-key: accepting only records decisions, it
  does not modify files, so it needs no confirm. Reject-all modifies the
  tree and gets one.
- Help line and `/hunks` subcommand description updated (`R reject all`).

### Seam fixes found while wiring (both in `internal/hunkreview`)

1. `Hunks()` errored after a reject-all deleted an agent-created file:
   the absent-baseline branch ran `git diff --no-index /dev/null <missing>`
   which fails. A missing working file now yields an empty diff (it
   matches its absent baseline), so `Refresh()` after `R` recomputes to
   zero hunks instead of erroring.
2. The HEAD-fallback diff branches (skipped-baseline files) used
   `gitOutput`, which drops output on git's exit-1 ("differences") and
   dies with exit 128 because gitcmd's hardened `diff.external=`
   override is invoked for a real diff. They now use a new
   `gitDiffOutput` helper (exit-1 tolerant, `--no-ext-diff`), mirroring
   `gitNoIndexDiff`. Without this, `Hunks()` — and therefore the picker
   and the post-restore `Refresh()` — failed outright whenever a
   skipped-baseline file was part of the turn.

### Tests (`cmd/hunk_picker_test.go`)

- `TestHunkPickerRejectAllRestoresBaseline`: git fixture with a user
  pre-edit (line A), an agent edit (line B) and an agent-created file.
  First `R` arms only (disk untouched), Esc cancels (picker stays open,
  edits intact), `R`+Enter confirms: line B back at baseline, created
  file gone, user line intact, picker refreshed to 0 hunks.
- `TestHunkPickerRejectAllReportsSkippedBaseline`: tiny caps make
  `big.txt`'s baseline skipped. `R`+`R` confirms: the restorable file is
  restored, `big.txt` is left untouched, and the status carries the
  verbatim "no baseline in shadow" report naming it.

## Item 2 — Daemon follow-up producer + enqueue-lane drain

### Seam evidence and design choice

The audit brief offered two delivery semantics and left the choice to the
implementation. The brief also floated "next-request delivery" (queue now,
deliver on the next `/v1/chat`). Code evidence rules that literal shape
out for the engine queues:

- `handleChat` builds a **fresh `*engine.Session` per HTTP request**
  (`s.newSession(req)`) and persists only messages/journal
  (`persistDaemonSession`). The session's `PromptQueue` and
  `SteeringQueue` are in-memory and are discarded with the session.
  `Session.FollowUp`/`EnqueuePrompt` therefore cannot survive to a next
  HTTP request; next-request delivery would need a new durable
  daemon-side queue with its own exactly-once/eviction design.
- The live session *does* exist for the whole generation, registered per
  request (steer/cancel maps). Run-end delivery over that live session
  needs no new storage and matches the TUI host exactly:
  `drainFollowUpsAtRunEnd` (`cmd/chat_submit.go`) drains follow-ups via
  `Session.DrainFollowUps` at run end and submits them as subsequent
  turns. This is audit5 candidate 7's primary scope.

**Chosen:** run-end delivery inside the original chat request. Queued
prompts are delivered as successive turns (next-turn delivery) merged
into the same SSE/buffered response. This is the "consumer drains at run
end" half of the chosen direction; the literal next-HTTP-request variant
is rejected on the evidence above.

### Producer API

The existing steer API was `SteerRequest{message}` queueing on the
generation's `SteeringQueue` (200 `{"steered":true}`, 404 with no active
generation). Two shapes were implemented, both sharing one handler
(`handleQueuedMessage`) and identical auth/rate wrappers in `routes()`:

- `POST /v1/sessions/{id}/steer` gains an optional `mode` field:
  `steer` (default, unchanged legacy behavior/shape), `follow_up`,
  `enqueue` (aliases `followup`/`follow-up` normalize).
- `POST /v1/sessions/{id}/follow-up` — dedicated route, default mode
  `follow_up` (mode field still accepted).

follow_up queues via `Session.FollowUp`, enqueue via
`Session.EnqueuePrompt`, on the live session registered in `handleChat`
(new `liveSessions` map beside `steerers`, same lifetime). Responses:
202 `{"follow_up_queued":true,"mode":"follow_up","id":"pq-…"}` /
`{"enqueued":true,...}`; steer stays 200. 404 `no_active_generation`
when idle (steer parity), 400 `invalid_mode` for unknown modes.

**Legacy `REFLECT_QUEUE_MODES=0`:** typed lanes off. The engine loop
drain-alls the steering queue between batches (`stream.go`), so a
`FollowUp` steering copy would splice mid-run and strand its
PromptQueue copy — the same reason the TUI producer refuses typed
queueing in legacy mode. The daemon therefore **rejects**
follow_up/enqueue with 409 `queue_modes_disabled` naming the kill
switch (rather than falling back to steer semantics, which would
silently change delivery timing), and queues nothing. Steer is
unaffected.

### Consumer (drain point)

`streamWithQueuedTurns` wraps the first generation's event channel in
`handleChat`, before the SSE/buffered dispatch, so both completion paths
consume one merged channel unchanged and persistence (which happens when
the channel closes) includes auto-delivered turns:

1. Forward the primary run. On error event, cancellation, or legacy
   mode: stop — never resurrect a failed/cancelled generation.
2. Drain the follow_up lane (`Session.DrainFollowUps`, drains both
   queue copies so delivery is exactly once), then the enqueue lane
   (`PromptQueue.DrainMode(QueueEnqueue)`) — follow_up-before-enqueue,
   matching the TUI run-end order, FIFO within each lane.
3. For each prompt: `AddUser` + `Stream` again, forwarding events.
   Re-drain after each batch so prompts queued during an auto-delivered
   turn are picked up. Cap: `maxQueuedTurnsPerRequest = 8` per chat
   request; at the cap the remainder is logged and dropped with the
   per-request session rather than extending the response indefinitely.
4. The live-session registration is dropped when the merged channel
   closes (in addition to `handleChat`'s defer), so a producer racing
   the response tail gets the same 404 as steer parity instead of
   queueing onto a dying session.

`api/openapi.yaml` documents the extended steer operation and the new
follow-up operation (the parity test pins routes to the spec);
`docs/DAEMON-PORT-THREAT-MODEL.md` lists both routes.

### Tests (`internal/daemon/followup_route_test.go`)

A blocking echo client holds the primary generation open so producers
queue mid-run deterministically:

- `TestDaemon_FollowUpEndpointQueuesAndDrainsAfterRun`: follow-up via
  the dedicated route drains exactly once after the run, in order,
  inside the same chat response; both queue copies empty afterwards;
  producer 404s after the generation ends.
- `TestDaemon_EnqueueLaneDrainsFIFOAfterRun`: two enqueue prompts (one
  per route shape) run FIFO after the primary turn, exactly once each.
- `TestDaemon_FollowUpLegacyQueueModesRejected`: `REFLECT_QUEUE_MODES=0`
  → 409 `queue_modes_disabled`, nothing queued; steer still 200.
- `TestDaemon_FollowUpEndpointAuthMethodAndValidation`: no/wrong auth →
  401 with no queueing side effect; GET → 405; bogus mode → 400
  `invalid_mode`; unknown session → 404.

## Out of scope

- No TUI `/enqueue` gesture (audit: in the TUI the enqueue lane
  duplicates follow_up exactly; the drain is for embedder/daemon hosts).
- No ACP follow-up verb (audit: the v1 wire has nowhere to put it).
- No durable cross-request queue (evidence above; a daemon-owned
  persistent pending queue would be a separate design).
- The `A` accept-all key intentionally remains confirm-free (it records
  decisions only; it does not modify the tree).
