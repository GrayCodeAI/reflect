# Top20 improve3 batch C: compaction tombstone pointers default-on (G20 follow-up)

Base: `main` @ fbfdad7d. Branch: `feat/improve3-batch-c`.
Source: candidate 7 in `docs/plans/top20-improve2-batch-d.md` (assessed,
skipped pending intent) and the G20 decision in
`docs/plans/top20-p1-session-events.md`.

## Decision (user intent given)

The user has explicitly approved flipping compaction tombstone pointers to
the default. This batch implements that flip; it supersedes the
improve2-batch-d candidate-7 "skipped, pending intent" verdict (pointer
appended there) and the G20 plan's "default (gate unset) is byte-identical"
note (superseded note appended there).

## Gate semantics

`CompactionTombstoneEnabled()` (`internal/engine/context_compaction.go`)
now follows the repo's default-on env-bool convention
(`internal/flags` `envEnabled(env, defaultOn=true)`; `QueueModesEnabled`):

| `REFLECT_COMPACTION_TOMBSTONE` | Result |
| --- | --- |
| unset / empty | **enabled** (new default) |
| `1`, `true`, `yes`, `on` (case/space-insensitive) | enabled (former opt-in spellings still accepted) |
| `0`, `false`, `no`, `off` (case/space-insensitive) | **disabled** (opt-out) |
| any other / invalid value (`banana`, `2`, …) | **enabled** — fail-safe to the default |

Opt-out choice: invalid values fail safe to the *default* (enabled), not to
disabled. Rationale: symmetric with the default-on parsers above, and a typo
must not silently drop retained originals / the `segment_ids` audit link —
tying the dangerous direction to an explicit recognised opt-out spelling.
This is pinned by `TestCompactionTombstoneEnabledDefaultOn`.

Consequence: `segment_ids` on the compaction prune/summary/legacy facts is
now the default emission whenever a segment was persisted for the pass
(additive field, present since G20; logs without it still decode). With
`=0` the emitted prune/summary/legacy fact bytes are byte-identical to the
legacy pre-tombstone wire shape (pinned by exact-bytes assertions in
`TestRecordCompactionTombstonePointerGated`).

## Per-strategy coverage

Capture was already wired for the three G20 strategies; the flip changes
which side of the gate is the default:

| Strategy | Capture site | Before flip | After flip |
| --- | --- | --- | --- |
| smart summary (`smartCompactBody`) | `compact.go` `persistCompactionSegment(compactedMsgs)` | unconditional (pre-G20 retention, INDEX-discoverable) | unchanged capture; `segment_ids` pointers now emitted by default |
| split-turn (`splitTurnCompact`) | `compact_split.go`, gated on `CompactionTombstoneEnabled()` | captured only with `=1` | **captures by default**; `=0` suppresses |
| truncate (`compact`, boundary-aware) | `engine.go`, gated on `CompactionTombstoneEnabled()` | captured only with `=1` | **captures by default**; `=0` suppresses |

Notes:

- Smart capture stays unconditional, as it was before G20 (segment files
  are retrievable via the per-session `INDEX.md` regardless of pointers);
  the flip only gates pointer *emission* there. Under `=0`, split/truncate
  capture is suppressed and no facts carry pointers (smart segments may
  still be written, unreferenced by events — the pre-flip gate-off
  behaviour). This asymmetry is intentional and documented in code
  (`compact.go`).
- The other registry strategies (provider-native, micro, session-memory,
  relevance-prune) capture no segments and are unchanged — G20 scoped
  tombstone capture to smart/split/truncate, and when they run through
  `recordCompaction` no segment pointer is emitted for their pass.
- Segment detail (`REFLECT_COMPACTION_SEGMENT_DETAIL`) is unaffected.

## Tests

In `internal/engine/compact_tombstone_test.go`:

- `TestCompactionTombstoneEnabledDefaultOn` — full spelling table:
  unset/empty, explicit-on spellings, opt-out spellings, invalid → enabled.
- `TestRecordCompactionTombstonePointerGated` — default emits
  `segment_ids` on prune/summary/legacy facts; `=0` emits none and the
  marshalled fact bytes are exactly the legacy wire strings.
- `TestCompactionStrategiesEmitTombstoneByDefault` — end-to-end per
  strategy (smart incl. `[Conversation summary]` path assertion, split via
  oversized-turn detection, truncate): segment file persisted under the
  session's `compaction/` dir containing the dropped-range marker verbatim,
  and prune/legacy facts carry the segment pointer.
- `TestCompactionTombstoneOptOutStrategies` — `=0`/`off`/`false`: truncate
  and split capture nothing (no segment file, no pointer); smart emits no
  pointers.
- `TestTombstonedCompactionFactsRoundTripSessionLoad` — tombstoned facts
  survive `session.Save`/`session.Load` + `eventlog.DecodeWire` with
  `segment_ids` intact on all three fact types, segment file still on disk.
- `TestPersistCompactionSegmentRetainsOriginals` — pre-existing retention
  test, unchanged.

## Verification

- `go build ./...` — clean.
- `go test ./internal/engine/ -run 'Compact|Tombstone' -count=1` — pass.
- `go test ./internal/engine/ -count=1` — pass (full engine package).
- `gofmt -l internal/engine/` — clean.

## Docs updated

- `docs/plans/top20-improve2-batch-d.md` — superseded pointer appended to
  the candidate-7 verdict (original verdict preserved).
- `docs/plans/top20-p1-session-events.md` — superseded-default note in the
  G20 decision + decision summary.
- `docs/plans/top20-improve2-integration.md` — superseded pointer on the
  candidate-7 verdict.
- `docs/user-guide/17-sessions.md` — Compaction section now documents the
  default-on retention/pointers and the `=0` opt-out (the user guide
  previously did not mention the env var).
