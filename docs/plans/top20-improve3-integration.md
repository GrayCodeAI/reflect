# Top20 improve3 — integration of batches A–D

*Branch:* `feat/improve3-integration` (base `main` @ `fbfdad7d`).
*Worktree:* `wt-feat/wt-feat/improve3-integration` (the registered
`improve3-integration` worktree; the nominal
`wt-feat/improve3-integration` path does not exist).
*Plan docs:* `top20-improve3-batch-a.md` … `top20-improve3-batch-d.md`
(carried in from each branch). No push/PR performed.

## Merge order and results

Merged one at a time in the prescribed overlap-aware order, with
`go build ./...` after each merge; every build passed.

| # | Branch (tip) | Subject | Merge commit | `go build ./...` |
| --- | --- | --- | --- | --- |
| 1 | `feat/improve3-batch-c` (`4c8edd5f`) | Compaction tombstone pointers default-on | `fdc8cd48` | pass |
| 2 | `feat/improve3-batch-b` (`f913235a`) | Unified 32KiB instruction budget (cross-agent + rules folded in) | `4011c5c3` | pass |
| 3 | `feat/improve3-batch-a` (`978c2528`) | Pure-Go CodeMatch control-flow families | `a9dcf494` | pass |
| 4 | `feat/improve3-batch-d` (`0cabe16e`) | `/approvals` surface for persisted pending approvals | `6a931ee6` | pass (also `CGO_ENABLED=0`) |

No integration fix commits were needed (lint clean, see below).

Total vs base (before this doc): 31 files changed, 3315 insertions,
155 deletions (including the four plan docs, docs pointers, and all
branch tests).

## Conflicts and resolutions

There were **no textual conflicts** in any of the four merges; every
merge was a clean `ort` merge, so no both-sides/manual resolution was
needed and no tests were altered by integration. The single shared
file anticipated in the brief resolved automatically and both sides
were verified present afterwards:

- **`docs/plans/top20-improve2-batch-d.md` (batch-c #1 vs batch-a #3):**
  batch-c adds a "Superseded by improve3-batch-c" note after the
  Candidate-7 section; batch-a appends a "Superseded pointer" section
  at end-of-file for the CodeMatch control-flow notes. Git auto-merged
  both; post-merge grep confirms both sections present (lines ~197
  and ~213). Docs only; no code overlap.
- **batch-c (engine compaction) vs batch-b (config budget):** disjoint
  (engine vs `internal/config`); docs pointers in batch-c touched
  `top20-improve2-*`/`top20-p1-session-events`/user-guide, none of
  which batch-b touched. Composes trivially.
- **batch-a (tool CodeMatch) vs batch-b (config):** disjoint.
- **batch-d (`/approvals`):** `internal/features/commands/catalog.go`
  and `internal/engine/pending_approval_store.go` were touched only
  by batch-d; new `cmd/chat_subcommand_approvals.go` collides with
  nothing. Env interaction checked as flagged: tombstone default-on
  (batch-c) changes compaction event facts (`segment_ids`), while
  approvals tests assert on persisted pending-approval records. No
  approvals/pending-store test asserts the old tombstone default —
  `pending_approval_store*.go` and the approvals cmd files contain
  no tombstone references at all — and the engine
  `Compact|Tombstone|PendingApproval|Approval` and cmd `Approval`
  test groups all pass on the integrated tree.

## Verification

Run on the integrated tree (all four merges):

- `go build ./...` — pass (after each merge, and at the end).
- `CGO_ENABLED=0 go build ./...` — pass.
- `gofmt -l cmd internal` — clean (no output).
- `go vet` on touched packages (`cmd/...`, `internal/engine/...`,
  `internal/config/...`, `internal/tool/...`,
  `internal/features/commands/...`) — pass.
- `make boundaries` — pass (ecosystem/feature-boundary/relay/
  internal-layer/package guards; expected warnings about the
  not-checked-out `graycode-eco` sibling only).
- `make lint` — pass, `0 issues` on first run; no branch-introduced
  mechanical fixes were needed.
- `go test ./... -count=1` — **pass**: 172 packages `ok`, 0 `FAIL`,
  16 packages with no test files (188 package lines total). No
  integration-caused failures and no branch-owned failures remained
  (nothing to distinguish — the full suite is green as-is).
- Targeted pre-full-suite checks, all pass: `internal/config`,
  `internal/tool`, `internal/features/commands` package tests;
  `internal/engine -run Compact|Tombstone|PendingApproval|Approval`;
  `cmd -run Approval`.
- CodeMatch spot check, both modes:
  - cgo: `TestCodeMatchGoControlFlowParity` — pass, all 18 subtests
    (if/for/range/switch/type-switch/select/send/dec/fallthrough/break).
  - `CGO_ENABLED=0`: `TestCodeMatchGoControlFlowParity` (same 18
    subtests) plus pure-Go-only `TestCodeMatchPureGoControlFlowPatterns`
    (13 subtests) — pass. The earlier
    `if_statement_unsupported` honest-error case is correctly gone,
    replaced by honest errors for non-bundled-grammar nodes
    (`switch_statement`, `case_clause`, …).

## Remaining issues / out of scope (unchanged from the batches)

- None integration-caused. Per-batch out-of-scope items stand as
  documented in each `top20-improve3-batch-*.md` (e.g. batch-a:
  non-Go pure-Go CodeMatch remains Go-only/honest-error; batch-b:
  further budget-policy tuning; batch-c: full projection-driven live
  transcript not attempted; batch-d: approvals mutations beyond the
  shipped surface, if any, per its plan doc).
- No push/PR performed (per task instructions).
