# Top20 improve — integration of batches A–E

*Branch:* `feat/improve-integration` (base `main` @ `a48f1d9d`).
*Worktree:* `wt-feat/wt-feat/improve-integration` (the `improve-integration` worktree registered from this repo).
*Plan docs:* `top20-improve-batch-a.md` … `top20-improve-batch-e.md` (carried in from each branch).

## Merge order and results

Merged one at a time with `go build ./...` after each; every build passed.

| # | Branch (tip) | Subject | Merge commit | `go build ./...` |
| --- | --- | --- | --- | --- |
| 1 | `feat/improve-batch-c` (`b755347a`) | quota attribution + `/follow-up` | `92e71971` | pass |
| 2 | `feat/improve-batch-a` (`4b4ddc6c`) | LSP UTF-16 + `/context` inspector | `6e096dab` | pass |
| 3 | `feat/improve-batch-d` (`62b81db1`) | hierarchy triggers + classifier audit | `4f57fe84` | pass |
| 4 | `feat/improve-batch-b` (`0bf1516c`) | skills quarantine CLI + read-only `AI?` | `7e34f7f0` | pass |
| 5 | `feat/improve-batch-e` (`b36dfc67`) | FTS5 search, consent approve, `/branches` leaves, `--from-tasks` paths | `ce530835` | pass |

Total vs base (before this doc): 77 files changed, 5732 insertions, 187 deletions (including the five plan docs and tests).

## Conflicts and resolutions

There were **no textual merge conflicts** in any of the five merges. The only file touched by more than one branch is `cmd/mission.go` (batch-c and batch-e), verified programmatically:

- batch-c touches `applyUsageLimitsToMissionConfig` (quota-axis mapping + comment).
- batch-e touches the `--from-tasks` help paragraph at the top of the same file, plus `cmd/mission_graph.go`.
- Git auto-merged the disjoint hunks; the integrated file (`96c28f49` → `b9643506`) contains both the quota mapping (`PerWorkerProjectTokenQuota` … `PerWorkerQuotaWindow`) and the declared-paths help text, and `mission_graph.go` carries `DeclaredPaths: task.DeclaredPaths()`. Both sides composed as intended; no manual resolution was needed.

Other anticipated overlaps checked and found disjoint or preserved:

- Batch-a prompt-path refactor: `BuildDeferredContextWithDirs` now consumes `LoadInstructionInventory` (`inventory.Startup` / `inventory.GlobalRules`) — the same classification `/context` renders. No other branch touched `internal/config`, so behaviour is exactly as batch-a shipped; pinned by batch-a's inspector/prompt cross-check tests.
- Batch-b golden help (`testdata/golden/help_root.txt`, the only golden file): batch-e's consent `approve` is a subcommand under `extensions consent`, so the root help line `extensions  Manage extensions and their recorded consent` is unchanged. No union/update of the golden was required (full test run confirms the golden test passes).
- Batch-c `chat_update.go` follow-up intercept vs batch-e `/branches` leaves in `chat_commands_session.go` / `chat_update_overlays.go`: different files, no interaction.
- Batch-d `internal/tool/*` vs batch-a `internal/tool/lsp.go` (UTF-16 delegation): batch-d did not touch `lsp.go`; both compose (rename delegates to `internal/lsp` encoding conversion, hierarchy triggers live in the other tools).

## Verification

Run on the integrated tree (`ce530835` plus this doc):

- `go build ./...` — pass (after each merge, and at the end).
- `CGO_ENABLED=0 go build ./...` — pass.
- `gofmt -l cmd internal` — clean (no output).
- `go vet` on all touched packages (`cmd`, `internal/config`, `internal/engine/...`, `internal/features/...`, `internal/lsp`, `internal/multiagent`, `internal/plugin`, `internal/tool`, `internal/usage`) — pass.
- `make boundaries` — pass (ecosystem/feature-boundary/relay/internal-layer/package guards; expected warnings about the not-checked-out `graycode-eco` sibling only).
- `make lint` — pass, `0 issues` (golangci-lint). No branch-introduced lint fixes were needed.
- `go test ./... -count=1` — **pass**: 172 packages `ok`, 0 `FAIL`, 16 packages with no test files (188 package lines total). No integration-caused failures; no branch-owned failures either — nothing needed fixing.

## Remaining issues

- None known. All five branches integrated; no push/PR performed (per task instructions).
