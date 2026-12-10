# Top20 improve6 — integration of batches A–D

*Branch:* `feat/improve6-integration` (base `main` @ `343e8051`).
*Worktree:* nominal `/mnt/data1/Desktop/GrayCodeAI/wt-feat/improve6-integration`
(registered initially at the nested `wt-feat/wt-feat/improve6-integration`
path; moved to the nominal path with `git worktree move` after merging,
mirroring improve5).
*Plan docs:* `top20-improve6-batch-a.md` … `top20-improve6-batch-d.md`
(carried in from each branch). No push/PR performed.

## Merge order and results

Merged one at a time in the prescribed overlap-aware order, with
`go build ./...` after each merge; every build passed.

| # | Branch (tip) | Subject | Merge commit | `go build ./...` |
| --- | --- | --- | --- | --- |
| 1 | `feat/improve6-batch-d` (`6beee14e`) | Rune-safe truncations (`config/truncate_utf8.go` + hierarchy/instructions/config/context_refs sites), quota-history compaction bound (`engine/usage_limits.go`), secret-output guardrail (`engine/guardrail_secret_output.go` + `tool_service` wiring + user-guide) | `cdb8c4c8` | pass |
| 2 | `feat/improve6-batch-a` (`46dd81cc`, 2 commits) | Curator flock reload-under-lock across instances/processes (`skillcurator`) + AuditLog single-write records (`tool/audit.go`) | `b28680ef` | pass |
| 3 | `feat/improve6-batch-c` (`2649359d`) | Otel `CachedTokens`/session-id attribution (`engine/stream.go`, `oteltrace` spans/host_events/exporter) + LSP UTF-8 column-unit labels (`tool/lsp.go`) | `5fb91be6` | pass |
| 4 | `feat/improve6-batch-b` (`96d1da23`) | Line-mode permission prompt timeout (`cmd/prompt_input.go` + tests, engine safety test) | `74041709` | pass |

No follow-up fix commit was needed: no branch-owned or
integration-caused failure surfaced (see Verification).

Total vs base `343e8051` (before this doc): 33 files changed,
2590 insertions, 109 deletions (including the four plan docs and all
branch tests). All four branch tips verified as ancestors of HEAD
(`git merge-base --is-ancestor` for each).

## Conflicts and resolutions

There were **no textual conflicts** in any of the four merges; every
merge was a clean `ort` merge, so no manual both-sides resolution was
needed and no branch tests were altered by merging. The overlap
flagged in the brief was verified semantically after merging:

- **batch-d (#1) vs batch-c (#3) — `internal/engine/stream.go` vs
  `tool_service.go` (the predicted OVERLAP watch):** disjoint as
  anticipated. Batch-d's guardrail wiring is in `tool_service.go`
  (plus `guardrail_secret_output.go` / `usage_limits.go`); it does
  not touch `stream.go`. Batch-c's engine change is only in
  `stream.go` (the `cached_tokens` tag from `lastUsage.CacheReadTokens`
  at the turn-end site and `s.SessionID()` for the session span).
  Post-merge both sides are present and compose: the diff from
  batch-d's tip to HEAD for `tool_service.go` is empty (batch-a/c/b
  did not touch it), `stream.go` carries batch-c's attribution, and
  the full `internal/engine` and `internal/observability/oteltrace`
  suites pass.
- **batch-a (#2) and batch-b (#4):** disjoint as expected, verified by
  the clean merges and the full-suite pass. Batch-a touched
  `skillcurator` + `tool/audit.go`; batch-b touched
  `cmd/prompt_input.go` + `engine/safety` test — no shared files with
  any earlier merge.

## Verification

Run on the integrated tree (all four merges):

- `go build ./...` — pass (after each merge, and at the end).
- `CGO_ENABLED=0 go build ./...` — pass.
- `gofmt -l cmd internal` — clean (no output).
- `go vet` on touched packages (`cmd`, `internal/config`,
  `internal/engine`, `internal/engine/safety`,
  `internal/intelligence/skillcurator`,
  `internal/observability/oteltrace`, `internal/tool`) — pass.
- `make boundaries` — pass (ecosystem/feature-boundary/relay/
  internal-layer/package guards; expected warnings about the
  not-checked-out `graycode-eco` sibling only).
- `make lint` — pass, 0 issues (no mechanical fixes needed).
- `go test ./... -count=1` — **pass: 172 packages `ok`, 16 with no
  test files, 0 `FAIL`** (188 package lines). No integration-caused
  or branch-owned failures surfaced, so no follow-up fix commit was
  required and no test was weakened or skipped.

## Remaining issues / out of scope (unchanged from the batches)

- None integration- or batch-caused: the full suite is green on the
  integrated tree.
- Per-batch out-of-scope items stand as documented in each
  `top20-improve6-batch-*.md`.
- No push/PR performed (per task instructions).
