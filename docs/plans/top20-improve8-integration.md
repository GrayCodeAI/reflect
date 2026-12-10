# Top20 improve8 — integration of media + batches A–D

*Branch:* `feat/improve8-integration` (base `main` @ `ce300c72`).
*Worktree:* `/mnt/data1/Desktop/GrayCodeAI/wt-feat/wt-feat/improve8-integration`
(registered at the nested `wt-feat/wt-feat/improve8-integration` path;
that is the path `git worktree list` reports for this branch).
*Plan docs:* `top20-improve8-media-wiring.md`, `top20-improve8-batch-a.md` …
`top20-improve8-batch-d.md` (carried in from each branch).
No push/PR performed.

## Merge order and results

Merged one at a time in the prescribed overlap-aware order, with
`go build ./...` after each merge; every build passed.

| # | Branch (tip) | Subject | Merge commit | `go build ./...` |
| --- | --- | --- | --- | --- |
| 1 | `feat/improve8-batch-media` (`b4b21896`) | Media/STT wiring moved to cmd composition root (`cmd/media_backends.go`, `cmd/root.go` `PersistentPreRunE`, gateway `GenerateImage`/`Transcribe` facades, doctor/`backend_status` text); tagged `media_engine` wiring deleted from `internal/provider/gateway` (tag now a no-op) | `5934fcc3` | pass |
| 2 | `feat/improve8-batch-d` (`8c73d508`) | `toolsafety.TruncateHeadTail` (+ engine UTF-8 snap sweep, 35 engine files), `automemory.UnindexedTopicSlugs` (+ `/memory` + Memory tool list), hunkreview shadow prune (`DefaultShadowRetention`), hygiene deletions (`extensionconsent` defaults, `mention` fuzzy cluster, workspace `SortedCandidateAttempts`, `AuditEntry.BackupRef`, `ConversationManager` family + `selective_rag`), 5 guide fixes | `e098271b` | pass |
| 3 | `feat/improve8-batch-c` (`f8fb5a77`) | otel tool `session.id` on spans/host events (`oteltrace/spans.go`) + evalloop ATIF token splits (`evalloop` session/trial/result + ATIF convert) | `1ca371ca` | pass |
| 4 | `feat/improve8-batch-a` (`a1e55ee2`) | MCP reuse-on-register (`tool/mcp_tool.go`, `mcp/server`) + shared `LSPManager` (`lsp/shared_manager.go`, `harness_tool_plugins` wiring, refactor manager, format hook) | `69fa8e5a` | pass |
| 5 | `feat/improve8-batch-b` (`049b066d`) | Shared process-wide `securitylog` handle (`engine/shared_securitylog.go`, `security_events.go`, `pending_approval_store.go`) + real LSP hover (`lsp` client `Hover`, `tool/lsp.go` hover case, `mcp_lsp` hover delegation) | `4578df32` | pass |

All five branch tips verified as ancestors of HEAD
(`git merge-base --is-ancestor` for each). No branch tests were
weakened, skipped, or altered by merging; no follow-up fix commit
was needed (lint was clean on the integrated tree).

## Conflicts and resolutions

**None.** All five merges were clean `ort` merges — no conflicts,
no modify/delete resolutions, no both-sides edits were required.
The overlap-watch items were instead verified composed in the
merged tree:

- **batch-c (#3) vs batch-d (#2) — toolsafety:** batch-d's
  `TruncateHeadTail`/`TruncateToUTF8Boundary` helpers and tests
  (`internal/toolsafety/truncate_utf8.go`) and the engine snap sweep
  (`toolsafety.` referenced from 34 files under `internal/engine`)
  survive batch-c untouched (batch-c only adds
  `internal/toolsafety`-free files: `oteltrace/spans.go`,
  `evalloop/{runtime,session,trial}.go`, new tests). Conversely
  batch-c's `session.id` tagging (parent-span propagation in
  `oteltrace/spans.go`, including the `stream.go` agent-loop span
  path) is present and unaffected by batch-d's engine sweep,
  which did not touch `stream.go`/`session.go` cost/span hunks.
- **batch-a (#4) vs media (#1) — `harness_tool_plugins.go`:**
  disjoint as anticipated. Media moved gating to
  `cmd/media_backends.go` (wired from `root.go` `PersistentPreRunE`)
  and did not touch `harness_tool_plugins.go`; batch-a's shared
  `lsp.SharedManagerFromProject(cwd)` wiring for `LSPTool`,
  refactor tool, and `MCPLanguageServerTool` is present alongside
  the media wiring.
- **batch-b (#5) vs batch-a (#4) — `tool/lsp.go` / `mcp_lsp.go`:**
  composed. Batch-b's `hover` action (schema enum + honest-error
  fallback when no language server is configured +
  `client.Hover`/`formatHover` in `executeLanguageServer`) and
  `mcp_lsp` hover delegation replacing the honest-error path are
  present, and batch-a's shared-manager wiring (which lives in
  `cmd/harness_tool_plugins.go`, `lsp_format_hook.go`, and the
  refactor tool, not in the hover case) is intact.
- **batch-b (#5) vs batch-d (#2) — engine security files:**
  batch-d's sweep never touched `pending_approval_store.go`
  (verified in its diff), so batch-b's `appendSharedSecurityLog`
  conversion of `pending_approval_store.go` and
  `security_events.go` applied clean; `toolsafety` references in
  other engine files are unaffected.

## Verification

Run on the integrated tree (all five merges, before this doc):

- `go build ./...` — pass (after each merge, and at the end).
- `CGO_ENABLED=0 go build ./...` — pass.
- `go build -tags media_engine ./...` — pass (tag is now a no-op;
  previously this failed with an import cycle).
- `gofmt -l cmd internal` — clean (no files listed).
- `go vet` on touched packages (`cmd`, `engine/...`, `tool`, `lsp`,
  `mcp`, `toolsafety`, `provider/gateway`, `features/evalloop`,
  `observability/oteltrace`, `automemory`, `hunkreview`, `stt`,
  `workspace`, `extensionconsent`) — pass, no findings.
- `make boundaries` — pass (ecosystem/feature/relay-client/
  relay-engine/support-repo/layer/package boundary guards).
- `make lint` — pass, `0 issues` (golangci-lint). No branch-introduced
  lint fixes were needed.
- `go test ./... -count=1` — pass, exit 0: **173 packages ok,
  16 packages with no test files, 0 failures.** No integration or
  branch-owned failures to distinguish or fix; no tests weakened.

Diff vs base `main`: 106 files changed, 4365 insertions,
1412 deletions (plus this integration doc).
