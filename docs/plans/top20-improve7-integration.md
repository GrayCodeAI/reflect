# Top20 improve7 — integration of batches A–D

*Branch:* `feat/improve7-integration` (base `main` @ `a9523df4`).
*Worktree:* `/mnt/data1/Desktop/GrayCodeAI/wt-feat/improve7-integration`
(registered initially at the nested `wt-feat/wt-feat/improve7-integration`
path; moved to the nominal path with `git worktree move` before merging).
*Plan docs:* `top20-improve7-batch-a.md` … `top20-improve7-batch-d.md`
(carried in from each branch). No push/PR performed.

## Merge order and results

Merged one at a time in the prescribed overlap-aware order, with
`go build ./...` after each merge; every build passed.

| # | Branch (tip) | Subject | Merge commit | `go build ./...` |
| --- | --- | --- | --- | --- |
| 1 | `feat/improve7-batch-c` (`c9cf7b3b`) | toolsafety `TruncateToUTF8Boundary` helper consolidation (`config` delegate, tool sites, engine `tool_service` elision sites, `lsp.go` diagnostics seam), otel `HostEvent` `CostUSD` threading (`stream.go` `turnCostUSD` + `cost_usd` tag, `spans.go` `atofTag`) and `TurnID` removal | `ac71d8a0` | pass |
| 2 | `feat/improve7-batch-a` (`3ce7702d`) | Line-mode ask-user timeout bound (`cmd/prompt_input.go`, `interactivePromptTimeout`) + MCPLSP delegation to `LSPTool.run` (`tool/mcp_lsp.go`, `lsp.go` `Execute`/`run` split, `symbols` case) | `3010dec2` | pass |
| 3 | `feat/improve7-batch-b` (`a2f270b2`) | Shadow retention (prior-turn hunk wipe in `hunkreview` + daemon `Close` defer) + shared process-wide file-audit handle (`engine/tool_service.go` `ensureFileAuditLog` rewrite, `tool/audit.go` `FileAuditEnabled` export) | `d1cfe2cc` | pass |
| 4 | `feat/improve7-batch-d` (`11f97d66`) | Orphan deletions (`oteltrace/session_trace.go`, `span_exporter.go`, `session/rewind.go`, legacy `lsp/lsp.go` + tests) + `internal/filelock` migration (`skillcurator`, `stablerules`, `securitylog` Verify) | `7afdd1af` | pass |

One follow-up fix commit was needed (branch-introduced lint, see
Verification): `6e80c548` — `fix(tool): use type conversion for MCPLSP
delegation (staticcheck S1016)`, changing batch-a's
`(LSPTool{Manager: t.Manager}).run(...)` to `LSPTool(t).run(...)`
(the two structs have identical fields). No test was weakened,
skipped, or altered.

All four branch tips verified as ancestors of HEAD
(`git merge-base --is-ancestor` for each).

## Conflicts and resolutions

Three merges were clean `ort` merges (two auto-merging the predicted
overlap files); batch-d produced one modify/delete conflict. No
branch tests were altered by merging.

- **batch-a (#2) vs batch-c (#1) — `internal/tool/lsp.go` (predicted
  overlap watch):** auto-merged and verified composed. Batch-a's
  delegation split (`Execute` decode-only, new `run(ctx, LSPInput)`,
  `symbols` case) and batch-c's truncation seam
  (`truncateDiagnosticsOutput` via `toolsafety.TruncateToUTF8Boundary`)
  are both present in the merged file.
- **batch-b (#3) vs batch-c (#1) — `internal/engine/tool_service.go`
  (predicted overlap watch):** auto-merged, disjoint hunks as
  anticipated. Batch-c's UTF-8 elision sites
  (`truncateOutputStructurally`, `PostProcess` summary) and batch-b's
  shared-audit rewrite (`sharedFileAuditLog` package vars,
  `tool.FileAuditEnabled()` gate check before the shared cache) are
  both present; batch-b's `tool/audit.go` change had no batch-c
  counterpart. Batch-c's `stream.go` cost threading was untouched by
  batch-b.
- **batch-d (#4) — modify/delete conflict on
  `internal/observability/oteltrace/span_exporter.go`:** batch-d
  deletes the orphan `SafeSpanExporter`; batch-c had modified it
  (one line: dropped `"turn.id"` from `allowedSpanAttributes`, part
  of its `TurnID` removal). Resolved in favour of deletion —
  batch-c's allowlist change is moot once the exporter is gone, and
  no file outside `span_exporter.go` referenced `SafeSpanExporter`
  or `allowedSpanAttributes` (grep-verified pre-resolution, tests
  included). Resolution committed in the merge commit `7afdd1af`.
- **batch-d (#4) — `host_events.go` compose:** auto-merged.
  Batch-c's `TurnID` removal + `CostUSD` field/`TurnEndedEvent`
  signature and batch-d's stale-comment fix (`SafeSpanExporter`
  reference → `otel_sdk.go` OTLP path) are both present.
- **batch-d (#4) — legacy `lsp/lsp.go` deletion vs batch-a's
  `tool/lsp.go`:** different files as anticipated; the
  `internal/lsp` package survives via its remaining files
  (`client.go`, `manager.go`, `encoding.go`, …) and both
  `tool/lsp.go` and `tool/mcp_lsp.go` still compile against it.
- **batch-d (#4) — `skillcurator` lock migration:** no other batch
  touched the curator; `internal/filelock` users post-merge are
  exactly `skillcurator`, `permissions/stablerules.go`, and
  `securitylog/securitylog.go`.

## Verification

Run on the integrated tree (all four merges):

- `go build ./...` — pass (after each merge, and at the end).
- `CGO_ENABLED=0 go build ./...` — pass.
- `gofmt -l cmd internal` — clean (no files listed).
- `go vet` on every touched package (`cmd`, `config`, `daemon`,
  `engine`, `features/session`, `filelock`, `hunkreview`,
  `skillcurator`, `lsp`, `oteltrace`, `permissions`, `securitylog`,
  `session`, `tool`, `toolsafety`) — pass.
- `make boundaries` — pass (ecosystem, feature, relay-client,
  relay-engine, support-repo, internal-layer, package-boundary
  guards).
- `make lint` — initially 1 issue: `internal/tool/mcp_lsp.go:96`
  staticcheck S1016 (branch-introduced by batch-a; batch-a's own
  branch presumably predates/skips this check). Fixed mechanically
  in `6e80c548` (conversion instead of struct literal); re-run:
  0 issues.
- `go test ./... -count=1` — **pass**: 173 packages `ok`, 16
  packages with no test files, 0 failures. No integration-caused or
  branch-owned failures surfaced, so no test fixes were needed
  beyond the lint fix above.

## Remaining issues

None known. The tree at HEAD is green on build (incl.
`CGO_ENABLED=0`), vet, gofmt, boundaries, lint, and the full test
suite. No push/PR performed, per instructions.
