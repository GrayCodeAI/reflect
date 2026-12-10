# Top20 improve2 — integration of batches A–D

*Branch:* `feat/improve2-integration` (base `main` @ `0c2907c5`).
*Worktree:* `wt-feat/wt-feat/improve2-integration` (the registered
`improve2-integration` worktree; the nominal
`wt-feat/improve2-integration` path does not exist).
*Plan docs:* `top20-improve2-batch-a.md` … `top20-improve2-batch-d.md`
(carried in from each branch). No push/PR performed.

## Merge order and results

Merged one at a time in the prescribed overlap-aware order, with
`go build ./...` after each merge; every build passed.

| # | Branch (tip) | Subject | Merge commit | `go build ./...` |
| --- | --- | --- | --- | --- |
| 1 | `feat/improve2-batch-c` (`8b8432a0`) | PolicyView from `Rules.Grants()` + classifier-audit persistence | `9fff0742` | pass |
| 2 | `feat/improve2-batch-a` (`ca54a579`) | Patch/SmartCreate via guarded writes | `5305386b` | pass |
| 3 | `feat/improve2-batch-d` (`71a87342`) | Pure-Go CodeMatch Go nodes, cross-agent `/context`, quota history archive | `58c7a585` | pass (also `CGO_ENABLED=0`) |
| 4 | `feat/improve2-batch-b` (`95699660`) | ACP extension consent via `request_permission` | `c0e578d5` | pass |

Plus one mechanical integration fix (see Lint below): `6128ba06`
removes the unused `loadCrossAgentInstructions` wrapper left by
batch-d.

Total vs base (before this doc): 39 files changed, 4600 insertions,
177 deletions (including the four plan docs and all branch tests).

## Conflicts and resolutions

There were **no textual conflicts** in any of the four merges. No pair
of branches shares a file at all (verified by intersecting the
`main..branch` name-only diffs pairwise), so every merge was a clean
`ort` merge and no both-sides resolution was needed. Anticipated
semantic overlaps were checked explicitly:

- **batch-a `internal/tool/hierarchy.go` vs batch-d:** batch-a's change
  there is comment-only (Patch/SmartCreate hierarchy-trigger notes);
  batch-d did not touch `hierarchy.go` (its config/code-match/engine
  files are disjoint). Composes trivially.
- **batch-d cross-agent `/context` (`internal/config`) vs batch-c:**
  batch-c did not touch the config inspector. Consumption is coherent:
  `BuildDeferredContextWithDirs` now emits `rec.Text()` for each
  `inventory.CrossAgent` record, `LoadInstructionInventory` populates
  that field via the same `loadCrossAgentInstructionRecords` loader,
  and `Text()` reproduces the previous
  `Cross-agent instructions (%s):\n%s` format exactly, so prompt bytes
  are unchanged while `/context` lists what is actually injected
  (including 10 KiB truncation honestly).
- **batch-d quota archive (`internal/engine/usage_limits.go`) vs
  batch-c engine changes:** disjoint files in the same package.
  Batch-c's classifier hook (`OnClassifierDecision` on the safety
  `PermissionEngine`, propagated through `clone()`, wired in
  `session.go` via `permission_service.go`) and batch-d's
  `pruneExpiredLocked` quota-history archive in `usage_limits.go`
  compose; the package builds and its full test suite passes.
- **batch-b ACP serve loop:** the reader-goroutine split survives
  intact in the integrated `internal/acp/server.go` — a dedicated
  reader goroutine scans lines, answers parse errors, and routes
  responses to server-initiated requests (permission *and* consent
  prompts) straight to their waiters while requests flow over a
  channel to the sequential dispatch loop. This is what prevents the
  inline session-build consent prompt from deadlocking against the
  read loop. `session/prompt` still runs on its own goroutine; the
  consent prompter is installed process-wide only while `Serve` runs
  and the previous default is restored on exit.

## Verification

Run on the integrated tree (all four merges plus the lint fix):

- `go build ./...` — pass (after each merge, and at the end).
- `CGO_ENABLED=0 go build ./...` — pass.
- `gofmt -l cmd internal` — clean (no output).
- `go vet` on all touched packages (`cmd`,
  `internal/acp`, `internal/config`, `internal/engine/...`,
  `internal/engine/safety/...`, `internal/extensionconsent`,
  `internal/hunkreview`, `internal/permissions/...`,
  `internal/tool`) — pass.
- `make boundaries` — pass (ecosystem/feature-boundary/relay/
  internal-layer/package guards; expected warnings about the
  not-checked-out `graycode-eco` sibling only).
- `make lint` — pass, `0 issues` after one mechanical fix. The first
  lint run flagged exactly one issue, branch-owned by batch-d (not
  integration-caused): `loadCrossAgentInstructions` in
  `internal/config/config.go` was unused — `git grep` at `71a87342`
  shows only its definition, since batch-d switched
  `BuildDeferredContextWithDirs` to the records path. Fixed by
  deleting the dead wrapper (`6128ba06`); the settings-aware variant
  `loadCrossAgentInstructionsWithSettings` is kept (used by
  `hierarchy_test.go`), and no tests were lost.
- `go test ./... -count=1` — **pass**: 172 packages `ok`, 0 `FAIL`,
  16 packages with no test files (188 package lines total). No
  integration-caused failures and no branch-owned failures remained
  after the lint fix above.
- `CGO_ENABLED=0 go test ./internal/tool/ -run CodeMatch -count=1` —
  pass: 18 top-level tests pass (including the pure-Go new-node and
  parity subtests), 1 expected skip (`TestCodeMatchPythonDef` —
  cgo/tree-sitter only by design; pure-Go builds are Go-only and
  non-Go languages error honestly).

## Candidate 7 — compaction tombstone verdict (not implemented)

Audit candidate 7 proposed flipping `CompactionTombstoneEnabled`
(`internal/engine/context_compaction.go`) from opt-in
(`REFLECT_COMPACTION_TOMBSTONE=1|true|yes|on`) to default-on.
Batch-d assessed it and skipped it, and this integration concurs:
it is a behaviour/default change, not purely additive — split-turn/
truncate compaction paths would start writing verbatim segment files
by default and event facts would grow `segment_ids` where they
previously omitted them. Per the batch instruction ("SKIP candidate 7
unless purely additive") it remains **unimplemented, pending a
product/intent call**. See `top20-improve2-batch-d.md` §"Candidate 7".

> **Superseded:** intent was subsequently given; candidate 7 was implemented
> in improve3-batch-c (tombstone pointers default-on, opt-out `=0`). See
> `docs/plans/top20-improve3-batch-c.md`.

## Remaining issues / out of scope (unchanged from the batches)

- Candidate 7 tombstone default flip (above) — superseded by improve3-batch-c
  (intent given; default-on).
- Cross-agent instruction bytes are still not folded into the 32 KiB
  instruction cap (separate prompt-behaviour change; batch-d is
  inspector + single-source refactor only).
- Pure-Go CodeMatch: block-wrapped statement families
  (`if`/`for`/switch/select/case) and non-Go languages remain honest
  compile-time errors, by design.
- Quota per-axis/sliding windows and git-toplevel quota keys remain
  design items.
- No push/PR performed (per task instructions).
