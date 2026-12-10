# Top20 improve5 — integration of batches A–D

*Branch:* `feat/improve5-integration` (base `main` @ `11831857`).
*Worktree:* `/mnt/data1/Desktop/GrayCodeAI/wt-feat/improve5-integration`
(the branch was registered at a nested `wt-feat/wt-feat/improve5-integration`
path; moved to the nominal path with `git worktree move` before merging).
*Plan docs:* `top20-improve5-batch-a.md` … `top20-improve5-batch-d.md`
(carried in from each branch). No push/PR performed.

## Merge order and results

Merged one at a time in the prescribed overlap-aware order, with
`go build ./...` after each merge; every build passed.

| # | Branch (tip) | Subject | Merge commit | `go build ./...` |
| --- | --- | --- | --- | --- |
| 1 | `feat/improve5-batch-b` (`9b08ab86`) | Quota-history CLI (`usage_limits` + `cmd/quota.go`) + daemon queued-prompt cap-drop notice (`streamWithQueuedTurns`, engine `StreamEvent`, openapi) | `7d4848d8` | pass |
| 2 | `feat/improve5-batch-a` (`d36a83c7`) | Oteltrace ended events (tool_service `Finish` sites, approval/compaction emission, stream session id) + hierarchy peek (tool optional interface, `HierarchyBudgetStatus`, hierarchy early-skip, `/context` line) | `1e5bde17` | pass |
| 3 | `feat/improve5-batch-d` (`c2e8fab2`) | CodeMatch goto/label parity, AuditLog writer wiring (choke point + `tool_service` lazy open), extension-consent prompt timeout | `5513d607` | pass |
| 4 | `feat/improve5-batch-c` (`0e2026d7`) | LSP UTF-8 position-encoding offering, negotiated encoding threaded through tool rename (and `refactor.go` caller) | `4596a2ca` | pass |

One mechanical integration fix commit followed the merges
(`13daa7c3`, see Verification), then this doc.

Total vs base `11831857` (before this doc): 51 files changed,
4261 insertions, 140 deletions (including the four plan docs, all
branch tests, and the one-line root-help golden refresh). All four
branch tips verified as ancestors of HEAD.

## Conflicts and resolutions

There were **no textual conflicts** in any of the four merges; every
merge was a clean `ort` merge, so no manual both-sides resolution was
needed and no branch tests were altered by merging. The overlaps
flagged in the brief were verified semantically after merging:

- **batch-b (#1) vs batch-a (#2) — `tool_service.go`/`stream.go`:**
  disjoint as anticipated. Batch-b touched
  `internal/engine/session.go` + `usage_limits.go` (engine side) and
  `internal/daemon/daemon.go` (`streamWithQueuedTurns` cap-drop
  notice, `DroppedQueuedPrompts` response metadata); it did not touch
  `tool_service.go` or `stream.go`. Post-merge both sides present:
  daemon cap-drop notice (`daemon.go` `streamWithQueuedTurns`) and
  batch-a's stream session id (`stream.go` agent-loop span carries
  `s.SessionID()`), oteltrace ended-event sites in
  `context_compaction.go`/`tool_service.go`, and the hierarchy peek
  (`HierarchyBudgetStatus` in `tool_service.go` + optional interface
  in `tool.go` + `/context` line in `cmd/chat_subcommand_context.go`).
- **batch-a (#2) vs batch-d (#3) — `internal/engine/tool_service.go`
  and `internal/tool/tool.go` (the predicted OVERLAP):** auto-merged
  cleanly (disjoint hunks) and verified composed. Post-merge
  `tool.go` carries both batch-a's `HierarchyBudgetStatus()` peek
  interface (line 266) and batch-d's `ToolContext.AuditLog` /
  `AuditToolName` fields (lines 334–343). Post-merge
  `tool_service.go` carries both batch-a's `HierarchyBudgetStatus()`
  implementation and batch-d's lazy audit wiring
  (`fileAuditLog`/`ensureFileAuditLog()` via `tool.OpenAuditLog`,
  wired as `AuditLog:`/`AuditToolName:` in `ExecuteOne`'s
  `ToolContext`); the diff of the merge vs batch-a's tip shows only
  the audit additions, i.e. no batch-a hunk was lost.
- **batch-d (#3) vs batch-c (#4) — `tool/lsp.go` vs audit wiring:**
  disjoint files as anticipated (batch-c: `internal/lsp/*`,
  `internal/tool/lsp.go` rename threading, `refactor.go` caller;
  batch-d audit: `internal/tool/tool.go` fields, `path_guard.go`
  `recordFileAudit` choke point, `tool_service.go` wiring). Post-merge
  the negotiated encoding is threaded through `tool/lsp.go`
  (`outcome.Encoding`, `applyWorkspaceEdit`/`applyTextEdits`/
  `positionOffset` take `lsp.PositionEncoding`) while the audit
  choke point in `path_guard.go`/`audit.go` is intact. Batch-c's
  `lsp_test.go`/`lsp_encoding_test.go` and batch-d's tool tests
  compose (full `internal/tool` and `internal/lsp` suites pass).

## Verification

Run on the integrated tree (all four merges):

- `go build ./...` — pass (after each merge, and at the end).
- `CGO_ENABLED=0 go build ./...` — pass.
- `gofmt -l cmd internal` — clean (no output).
- `go vet` on touched packages (`cmd`, `internal/daemon`,
  `internal/engine`, `internal/lsp`, `internal/observability/oteltrace`,
  `internal/tool`) — pass.
- `make boundaries` — pass (ecosystem/feature-boundary/relay/
  internal-layer/package guards; expected warnings about the
  not-checked-out `graycode-eco` sibling only).
- `make lint` — initially 2 branch-introduced `unconvert` issues in
  batch-c test fakes (`json.RawMessage(req.ID)` where `req.ID` is
  already `json.RawMessage`); fixed mechanically in `13daa7c3`.
  Re-run: **pass, 0 issues**.
- `go test ./... -count=1` — first integrated run: **171 packages
  `ok`, 16 with no test files, 1 package `FAIL`** (188 package lines).
  The sole failure was branch-owned, not integration-caused (see
  below): `TestScriptedTrialKeepsLargeFileInline`
  (`internal/features/evalloop`). **Fixed post-integration** (see
  item 2 below); the evalloop and full engine suites pass with the fix.
- CodeMatch spot check both modes — pass:
  `go test ./internal/tool/ -run CodeMatch` under CGO and
  `CGO_ENABLED=0` (tree-sitter goto/label queries vs pure-Go `go/ast`
  fallback).

### Failure classification (integration vs branch-owned)

Two failures surfaced on the first full run; both were reproduced on
the originating branch worktree and confirmed absent on base `main`,
i.e. **branch-owned, not merge artifacts**:

1. **`TestGoldenHelp/root_help` (`cmd`) — batch-b, FIXED in integration
   (`13daa7c3`).** Batch-b added the `quota` command to the Reference
   help group without refreshing `testdata/golden/help_root.txt`.
   Mechanical fix only: regenerated via the sanctioned
   `-update-golden` flag; the golden diff is the single added
   `quota  Inspect persisted per-project/agent usage quotas` line.
   `TestGoldenHelp` passes post-fix.
2. **`TestScriptedTrialKeepsLargeFileInline` (`internal/features/evalloop`)
   — batch-d, FIXED post-integration.** Failed identically on
   `feat/improve5-batch-d` (`c2e8fab2`), passed on `main` and on
   batch-a/batch-b. Root cause: batch-d's `ensureFileAuditLog()` in
   `tool_service.go` lazily opened the caller-state audit log
   (`tool.OpenAuditLog` → `MkdirAll <StateDir>/audit`) on the first
   tool execution, including inside isolated evalloop scratch trials,
   breaking the trial-isolation contract asserted by the test
   (`trial wrote to caller state: [d state/]`). Product decision taken
   at the session layer, mirroring the existing eval skips for
   classifier-audit and usage/quota recording: `isolateEvaluation`
   now calls `ToolService.SetFileAuditDisabled(true)`, so evaluation
   sessions never open the file-audit log in caller *or* trial state.
   Regression test `TestEvaluationSessionSuppressesFileAudit` pins
   both. No test was weakened or skipped.

## Remaining issues / out of scope (unchanged from the batches)

- None integration- or batch-caused: the sole full-suite failure
  (evalloop trial isolation) is fixed above; the evalloop and engine
  suites pass on the integrated tree.
- Per-batch out-of-scope items stand as documented in each
  `top20-improve5-batch-*.md`.
- No push/PR performed (per task instructions).
