# Top20 improve4 — integration of batches A–D

*Branch:* `feat/improve4-integration` (base `main` @ `c99bc5a4`).
*Worktree:* `wt-feat/wt-feat/improve4-integration` (the registered
`improve4-integration` worktree; the nominal
`wt-feat/improve4-integration` path does not exist).
*Plan docs:* `top20-improve4-batch-a.md` … `top20-improve4-batch-d.md`
(carried in from each branch). No push/PR performed.

## Merge order and results

Merged one at a time in the prescribed overlap-aware order, with
`go build ./...` after each merge; every build passed.

| # | Branch (tip) | Subject | Merge commit | `go build ./...` |
| --- | --- | --- | --- | --- |
| 1 | `feat/improve4-batch-d` (`d8335a17`) | Session-total hierarchy budget (bytes-aware `HierarchyClaimer` claim, engine claim/settle, formatter report) | `b50b1929` | pass |
| 2 | `feat/improve4-batch-a` (`a0d6518e`) | Quarantine reason sidecar, LSP format coverage (`structured_edit`/`patch`/`smart_create`), default-on curator recording | `8dc8cf2c` | pass |
| 3 | `feat/improve4-batch-c` (`e26542cc`) | Hunk picker reject-all restore + daemon follow-up/enqueue producer | `55300209` | pass |
| 4 | `feat/improve4-batch-b` (`7e7ac60b`) | Classifier audit history readback + `/rewind` checkpoints | `5ac9dad4` | pass (also `CGO_ENABLED=0` at end) |

No integration fix commits were needed before this doc (lint clean,
see below).

Total vs base (before this doc): 48 files changed, 4859 insertions,
158 deletions (including the four plan docs and all branch tests).

## Conflicts and resolutions

There were **no textual conflicts** in any of the four merges; every
merge was a clean `ort` merge, so no both-sides/manual resolution was
needed and no tests were altered by integration. A pre-merge
file-overlap check (`git diff --name-only c99bc5a4..<branch>` for all
six branch pairs) showed **zero overlapping files** between any pair
of batches, which matches the clean merges. The overlaps flagged in
the brief were verified semantically after merging:

- **batch-d (#1) vs batch-a (#2) — `patch.go`/`smart_create.go`:**
  disjoint as anticipated. Batch-d touched only
  `internal/tool/patch_smartcreate_guarded_test.go` (the
  `guardedTrackerCtx` claim parameter becomes the `HierarchyClaimer`
  seam type) plus `internal/tool/tool.go`/`hierarchy.go`; batch-a
  added LSP format hooks in the bodies of `patch.go`,
  `smart_create.go`, and `structured_edit.go`. Post-merge diff vs
  base confirms both sides present and composed in `patch.go`: the
  format loop runs over the same text-file set before the hierarchy
  append (`appendHierarchyInstructionsForPaths`), and in
  `smart_create.go` the format note lands in `out` before the
  hierarchy append. No hunk needed manual composition.
- **batch-b (#4) — `cmd/chat_submit.go`:** only batch-b touched this
  file among the four. The `/rewind` pending-confirmation block is
  inserted at the top of `submitUserMessage` (after the
  empty-input guard, before slash-suggestion handling); the earlier
  session-ux follow-up drain machinery in the same file
  (`drainFollowUpsAtRunEnd`, `drainPersistedPromptQueue`,
  `reclaimUnconsumedSteering` call sites) is on base `main` and is
  unchanged by the merge — verified present post-merge. Batch-b's
  catalog/tips/progressive-disclosure one-line updates touched files
  no other batch touched.
- **batch-c (#3):** disjoint as expected (`cmd/hunk_picker.go`,
  `internal/hunkreview`, `internal/daemon`, `api/openapi.yaml`); no
  other batch touched those files.
- **batch-a vs batch-b/c/d:** quarantine sidecar
  (`internal/plugin/skill_gate.go`, `cmd/skills_quarantine.go`),
  curator gate (`internal/tool/skill.go`), and audit/rewind files
  are mutually disjoint.

## Verification

Run on the integrated tree (all four merges):

- `go build ./...` — pass (after each merge, and at the end).
- `CGO_ENABLED=0 go build ./...` — pass.
- `gofmt -l cmd internal` — clean (no output).
- `go vet` on touched packages (`cmd`, `internal/config`,
  `internal/daemon`, `internal/engine`, `internal/features/commands`,
  `internal/features/session`, `internal/hunkreview`,
  `internal/plugin`, `internal/tool`) — pass. (`go vet ./...` also
  pass.)
- `make boundaries` — pass (ecosystem/feature-boundary/relay/
  internal-layer/package guards; expected warnings about the
  not-checked-out `graycode-eco` sibling only).
- `make lint` — pass, `0 issues` on first run; no branch-introduced
  mechanical fixes were needed.
- `go test ./... -count=1` — **pass**: 172 packages `ok`, 0 `FAIL`,
  16 packages with no test files (188 package lines total). No
  integration-caused failures and no branch-owned failures remained
  (nothing to distinguish — the full suite is green as-is).

## Remaining issues / out of scope (unchanged from the batches)

- None integration-caused. Per-batch out-of-scope items stand as
  documented in each `top20-improve4-batch-*.md` (e.g. batch-d: the
  256 KiB session-budget default is a tuneable constant flagged for
  product sign-off, env-overridable via
  `REFLECT_HIERARCHY_SESSION_BUDGET_BYTES`; batch-c: no ACP follow-up
  verb, per its plan doc).
- No push/PR performed (per task instructions).
