# P1 session/event-model audit + extension (G08/G09/G10/G20)

*Status:* Implemented (see Verification at the end; flipped only after tests pass)
*Source:* `reports/Top harness features for Reflect.md` matrix rows G08, G09, G10, G20
(sequencing note: ATIF/eval publishing needs the G08/G20 audit so exported
trajectories are replayable) and
`research_notes/Top harness features for Reflect/reflect_audit.md` §4/§5/§6.
*Branch:* `feat/top20-p2-extras` (shared worktree; a parallel agent owns all of
`cmd/` — this work stays in `internal/session/`, `internal/engine/` +
`internal/eventlog/`, and adds no `cmd/` changes).

## Existing (audit evidence, gathered before any change)

### G08 — event-sourced session log?

- **Append-only spine (logical): yes.** `eventlog.Log` exposes only append
  mutators (`Append`/`AppendSurface`/`AppendIgnorable`, seq assigned at append)
  and snapshot copies — no delete/mutate API
  (`internal/eventlog/log.go:14-15,30-70`). Monotonic seq is validated on load
  (`internal/eventlog/invariants.go:44-46`), and `Rehydrate` rebuilds the log
  from wire events with the same checks (`log.go:100-117`).
- **Physical durability differs by backend.** The WAL is a true on-disk append
  (`os.O_APPEND` + per-message `Sync`, `internal/session/session.go:362-387`).
  The default JSONL `Save`, by contrast, rewrites the whole file via
  temp-file + atomic rename (`session.go:177-338`, meta+messages+events at
  `:185-317`) — the spine *contents* are append-only, the file is not. The
  opt-in generations backend (`REFLECT_SESSION_BACKEND=generations`,
  `generations.go:24-27`) writes a new immutable `v1-gNNNN…` file per save and
  picks the highest as head (`generations.go:49-83,316-419`; predecessor
  retention is asserted in `generations_test.go:64-71`).
- **Versioned: yes, v0/v1.** `SessionFormatVersion = 1` in both copies
  (`session.go:39-43`, `internal/eventlog/event.go:221-226`). v0 = meta +
  message lines, byte-compatible; v1 adds the event spine after the messages
  (`session.go:213-215,256-260`). A missing `format_version` reads as 0
  (`migrate.go:149-173`); foreign versions are rejected in the generations
  migration path (`generations.go:238-240`) and for the eventlog `Meta` head
  (`invariants.go:25-31`).
  **Gap found:** the plain JSONL load (`readJSONL`, `session.go:731-787`) never
  checks the meta-line `format_version`, so a future-version file would load
  silently on the default backend. Fixed here (fail-loud, additive).
- **Adjacent migrations: exactly one step exists (0→1), no chain registry.**
  Legacy `.json` → `.jsonl` (`migrate.go:93-113`), header-only version bump
  preserving every other byte (`migrate.go:175-205`), explicit idempotent
  generation migration (`generations.go:476-506`), oversize guard
  (`migrate.go:137-147`). Correct for the only step there is; a future v2 must
  add a step, not a jump. This change adds a `MigratePath` helper that
  documents/enforces stepwise adjacency instead of inventing a registry.
- **Replay / deriveMessages projection: yes.**
  `eventlog.ProjectMessages` folds the spine (surface fold + compaction
  prune/summary) into the model-visible surface
  (`internal/eventlog/projection.go:26-119`, `surface.go:271-290`);
  `DecodeWire` validates before projection (`wire.go:103-113`);
  `JournalProjection` exposes it on the session (`internal/engine/journal.go:119-133`).
  Caveat, documented in-tree: strict live≡projection equality
  (`Reconstructible`, `journal.go:135-160`) only holds for transcripts built
  through journaled appends; transcript-mutating paths (compaction) are the
  exception — that is the G20 finding below.
- **One documented destructive exception:** `RepairJournal` truncates a
  corrupt spine tail to the last valid prefix (`branch.go:191-199`).

**G08 verdict:** already correct in substance (append-only spine, versioned
v0/v1 with fail-loud foreign-version rejection in most paths, single adjacent
migration step, replay projection). Deliverable = this audit + the
`readJSONL` version-gate fix + pinning tests + `MigratePath` adjacency helper.
No format change.

### G20 — compaction: tombstone or destructive rewrite?

**Verdict: destructive rewrite of the live transcript; not tombstone-equivalent.**

- Live messages are *replaced*: `smartCompactBody` builds
  `[summary, ack, tail…]` and calls `ApplyCompaction`, which swaps the slice
  (`internal/engine/compact.go:113-128`,
  `internal/engine/persistence_service.go:283-297`). The truncate fallback
  (`internal/engine/engine.go:109-116`) and split-turn compaction
  (`internal/engine/compact_split.go:148-163`) do the same. The 80%
  tool-result clear tier also rewrites content in the live slice
  (`compact_clear.go:90-94`).
- Verbatim segments are persisted **only by the smart-summary path**:
  `WriteCompactionSegment` writes `segment_NNNN.md` + an `INDEX.md` row under
  `<sessions>/<id>/compaction/`, best-effort
  (`compact.go:103-111`, `internal/engine/compact/transcript_segments.go:212-233`).
  Split-turn and truncate paths write no segment (single call site, verified
  by grep), and the returned segment path is discarded (`compact.go:108`).
- The durable trail exists but does not *point* anywhere:
  `recordCompaction` appends start → prune (a bare message **count**) →
  summary → end, plus the legacy `session.compacted`, *after* the mutation
  (`internal/engine/context_compaction.go:146-182`). `CompactionPruneFact`
  already has optional shadowed-seq fields (`internal/eventlog/lifecycle.go:35-46`)
  but nothing references the on-disk segment.
- Originals are nevertheless retained on disk for v1 sessions: the append-only
  spine still carries every pre-compaction message event and is written in
  full on Save (`session.go:261-317`). For v0 (messages-only) sessions the
  segment files are the only retention — and only the smart path writes them.
- Prune-before-summarize already exists: the 80% clear tier runs before
  compaction in `ManageContextBeforeTurn` (`context_governor.go:136-144`),
  and a relevance-prune strategy is wired in the strategy chain.
- Overflow → compact + retry-once already exists on the provider-error path:
  `emergencyCompact` (system + last 24, transient copy, not persisted or
  journaled) then one retry (`chat_service.go:256-263,285-302`; test at
  `chat_service_test.go:265-287`).

**G20 decision (env-gated, additive):** add optional `segment_ids` to the
compaction facts (old logs without the field still decode); capture the segment
id from *all three* strategies (smart, split-turn, truncate) behind
`REFLECT_COMPACTION_TOMBSTONE=1`; when the gate is on, `recordCompaction`
emits prune/summary/legacy facts referencing the segment id(s) — i.e. the
compaction becomes a tombstone pointer over retained originals (spine + segment
file) instead of an unreferenced rewrite. Default (gate unset) is byte-identical
to today. **Superseded default (improve3-batch-c):** the user subsequently
approved flipping the gate default-on — unset/unrecognised values now enable
pointers, and only `REFLECT_COMPACTION_TOMBSTONE=0|false|no|off` opts out
(restoring the byte-identical legacy facts); see
`docs/plans/top20-improve3-batch-c.md`. A full projection-driven live transcript (dropping the destructive
slice swap) is explicitly *not* attempted here: it would change every
compaction caller for no user-visible gain while the spine already retains
originals; the pointer is the missing audit link.

### G09 — steer / followUp / enqueue semantics

- Two seams exist. (1) `streaming.SteeringQueue`: priority-1 messages jump the
  queue (`internal/engine/streaming/steering.go:27-44`); the agent loop drains
  it **between tool batches** and journals the splice
  (`internal/engine/stream.go:1068-1086`). The daemon steer route enqueues
  here (`internal/daemon/daemon.go:1255-1279`; route at `:553` — the audit's
  `547-566` line range has drifted). (2) `engine.PromptQueue`: priority FIFO
  with combine-on-dequeue (`prompt_queue.go:33-72`,
  `prompt_queue_combine.go:115-156`), exposed via `Session.PromptQueue()`
  (`session.go:370-378`) but **not consumed by the agent loop at all** (only
  construction, the accessor, and tests reference it).
- No typed steer/followUp/enqueue distinction exists anywhere (no `followUp`
  in `internal/engine`); a follow-up queued mid-run would be drained at the
  next tool batch exactly like steering — wrong semantics, silently.

**G09 decision:** add a typed `QueueMode` (`steer` / `follow_up` / `enqueue`,
zero value = legacy behaviour) to `SteeringMessage` and `EnqueuedPrompt`
(additive fields only). `SteeringQueue` gains mode constructors and
mode-filtered drains (`DrainSteer`); `PromptQueue` gains `EnqueueMode` /
`DrainMode` / `DequeueMode`, and the combine gate refuses to merge
steer/followUp items into a plain turn. The loop's between-batches drain
switches to `DrainSteer` when `REFLECT_QUEUE_MODES` is enabled (default on,
legacy-identical because `""` mode = steer; `=0` restores drain-all).
`Session.Steer/FollowUp/EnqueuePrompt` are the typed host entry points;
follow-ups stay queued until run end (`DrainMode(QueueFollowUp)`), which is
the documented ordering contract. Live loop consumption of `PromptQueue` is
out of scope (hosts already drain their own queues; the typed modes make the
seam explicit and testable).

### G10 — session tree polish

- **Active leaf:** `ConversationGraph` tracks a single head
  (`conversation_graph.go:163-191`); `Fork` clones a node, records
  `forked_from`, and makes the clone the head (`:91-112`). There is no
  leaf/active-leaf vocabulary, no tree rendering, and no branch summary.
- **Fork lineage gap:** `Fork`/`ForkAtEvent`/`ForkSnapshotAs` set a
  `"fork of …"` *name* but never set `ParentSessionID` (`branch.go:37-52,97-112,292-297`),
  even though the meta line already persists `parent_session_id`
  (`session.go:206-209,765-769`). No clone operation exists (whole-session
  copy is only reachable via `ForkSnapshotAs` with a caller-built `*Session`).
- **Commands:** `/fork` exists (`cmd/chat_commands_session.go:194-237`),
  `/branches` exists but prints only the head id
  (`cmd/chat_subcommand_branches.go:16-28`), `/tree` and `/clone` do not
  exist. Per the worktree freeze, `cmd/` is owned by the parallel agent, so
  this change delivers the session-layer APIs (`RenderTree`, `CloneSession`)
  and defers the two-line `cmd/` wiring to a follow-up — noted, not silent.
- **Resume picker search/rename: already shipped, not rewritten.**
  Ctrl+S picker filters via `features/session.FilterEntries` (ID/name/preview/
  CWD scoring, `internal/features/session/filter.go:12-65`, used at
  `cmd/chat_session_picker.go:17-23`); `/rename` renames the session ID
  (`cmd/chat_commands_session.go:273-289`, `internal/session/rename.go:13-91`;
  generations backend refuses ID renames by design, `:20-22`). Missing only a
  *title* (display-name) rename that works on every backend: added as
  `RenameTitle` (sets `Session.Name`, persisted in meta at `session.go:193`).

**G10 decision:** additive `Session.BranchSummary` (persisted in meta,
`omitempty`); forks now set `ParentSessionID` + a deterministic one-line
`BranchSummary`; `Fork` on the conversation graph records `branch_summary`
metadata; new `internal/session/tree.go` provides `ActiveLeaf`, `Leaves`,
`BranchSummary(nodeID)`, and a deterministic `RenderTree` (active node marked);
`CloneSession` (new ID, or generated) and `RenameTitle` complete the set.

## Decision summary

Adopt-host (extend), additive-only persisted fields, concepts only (Pi
steer/followUp and dsh event-log shapes — no code copied). Behaviour changes
are env-gated: `REFLECT_COMPACTION_TOMBSTONE` (segment pointers; default-on
since improve3-batch-c, `=0` opts out),
`REFLECT_QUEUE_MODES=0` (kill switch for typed drains). The one ungated change
is the `readJSONL` future-version rejection, which only affects files this
build already claims to refuse everywhere else.

## Coordination

- Parallel agent (`docs/plans/top20-p2-extras.md`) owns `cmd/` (exec/output/
  recipes/watch) and is adding `Session.Space` (G43). This file's `cmd/`
  touch list is therefore empty; `/tree`/`/clone` wiring is left as a noted
  follow-up. `internal/session/session.go` edits here are in hunks disjoint
  from a `Space` field (struct field after `Name`, meta keys, `readJSONL`
  gate) — if both land, expect at most adjacent-line merge friction in the
  struct literal region.

## Verification

All run in the shared worktree on top of the parallel agent's G15/G27/G28/G35/G38/G39 commits:

- `go build ./...` — clean.
- `go test ./internal/session/... ./internal/engine/... ./internal/eventlog/... ./internal/daemon/... ./internal/features/session/...` — all pass, including 15 new tests: legacy-v0 load, future-version rejection, `MigratePath` adjacency, fork lineage/summary persistence, clone, title rename, legacy compaction-fact decode, graph active-leaf/leaves/summary/tree rendering, steering/prompt-queue mode lanes, combine exclusion, session typed lanes, tombstone gating (on/off byte-identity), and segment retention on disk.
- `CGO_ENABLED=0 go test ./internal/session/ ./internal/eventlog/... ./internal/engine/streaming/` — pass (release-config smoke).
- `go test ./cmd/ -run 'TestFork|TestSessionPicker|TestSteer|TestBranch'` — pass (read-only check; `cmd/` itself untouched by this change).
- `gofmt -l internal/session internal/engine internal/eventlog` — clean.
