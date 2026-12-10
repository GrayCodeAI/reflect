# Top20 follow-up integration (`feat/top20-followup-integration`)

Integrates the 7 top20 follow-up branches into one integration branch based
on `main@ead63a6d`, merged sequentially in low-conflict-first order with
`go build ./...` after each merge. No pushes/PRs were made from the
integration worktree.

## Merge order and results

| # | Branch (tip) | Merge commit | Result |
|---|---|---|---|
| 1 | `feat/eval-cases` (9670cd6b) | fd6ce020 | Clean. 5 evalloop cases + catalog counts. |
| 2 | `feat/codematch-go` (fcbecd25) | 9924fead | Clean. Pure-Go CodeMatch for Go in `CGO_ENABLED=0` builds. |
| 3 | `feat/quota-windows` (f0104002) | 91e1f23a | Clean. Rolling quota windows (settings + engine + options mapping). |
| 4 | `feat/skillstore-wiring` (6bc68933) | df374a0d | Clean auto-merge (`settings.go`, `cmd/options.go` union with #3 — see below). |
| 5 | `feat/hierarchy-tool-triggers` (41bdab03) | ff89b34e | Clean. Grep/Glob/Write/Edit hierarchy triggers; disjoint from #2 `code_match*` files. |
| 6 | `feat/session-ux-finish` (9bf9f752) | bc61dd0f | Clean. `/tree` + `/clone`, follow-up drain at run end. |
| 7 | `feat/consent-prompt` (f8533cee) | f9bd0ccb | Clean auto-merge (`chat_update.go` union with #6 — see below). |

Diff vs main at the #7 merge: 64 files, +5,471 / −136 (65 files including
this doc). 7 merge commits, 0 manual conflict resolutions, 0 follow-up fix
commits, 0 test edits.

## Overlap sites checked (predicted conflicts, all auto-composed)

Resolution principle: both-sides semantics win. No textual conflicts arose;
each predicted overlap site was verified by reading both branch diffs and
confirming the union in the merged tree (grep + targeted tests), rather than
trusting the auto-merge blindly.

- **#3 quota + #4 skillstore (`internal/config/settings.go`)** — union
  verified: quota's `QuotaWindowSeconds` (struct field, merge overlay,
  `SettingValue` / `SetGlobalSetting` keys, int-field get/set) and
  skillstore's `SkillDistillation` (struct field, `SkillDistillationEnabled`,
  project-safe strip, merge overlay, `SettingValue` / `SetGlobalSetting`
  keys) are all present. Targeted tests
  (`-run 'UsageLimits|SkillDistillation'` on `internal/config` + `cmd`) pass.
- **#3 quota + #4 skillstore (`cmd/options.go`)** — disjoint hunks: quota
  adds the `QuotaWindow` mapping in `usageLimitsFromSettings`; skillstore
  rewires `configureSessionStartup` lifecycle construction. Both present.
- **#2 codematch + #5 hierarchy (`internal/tool/`)** — disjoint files
  (`code_match*` vs `grep/glob/file_*/multiedit/hierarchy/tool.go`); `tool.go`
  change in #5 is comment-only. `./internal/tool -run 'Hierarchy|CodeMatch'`
  passes on the merged tree.
- **#6 session-ux + #7 consent (`cmd/chat_update.go`)** — disjoint
  mechanisms, both present: #6's `drainFollowUpsAtRunEnd` (defined in
  `chat_submit.go`, called from `streamErrMsg` and `handleStreamDone`) and
  #7's consent prompt handling (`consentReq` key routing,
  `consentAskMsg` / `consentPromptTimeoutMsg` cases). #5's
  `internal/engine/tool_service.go` comment change is in a different area
  and does not interact.
- **Tests preserved**: every branch's tests are carried unmodified. No test
  asserted behavior that another branch legitimately changed, so no test
  updates were needed; the full suite passes as merged.

## Verification (final tree, before this doc)

- `go build ./...` — pass (also run after each of the 7 merges).
- `CGO_ENABLED=0 go build ./...` — pass.
- `gofmt -l cmd internal` — clean (no files listed).
- `go vet` on touched packages (`cmd`, `internal/config`, `internal/engine`,
  `internal/tool`, `internal/extensionconsent`, `internal/features/...`) —
  pass.
- `make boundaries` — pass (ecosystem manifest valid; all boundary guards
  passed). Warnings about the `graycode-eco` repo not being checked out
  (fallback to the deprecated `ecosystem.yaml`) are environmental and
  pre-existing; guards still passed.
- `make lint` — 0 issues (no branch-introduced findings to fix).
- `go test ./... -count=1` — 172 packages ok, 0 FAIL, 16 packages with no
  test files (188 package lines). No integration-caused failures; no
  branch-owned failures either.
- Spot check `CGO_ENABLED=0 go test ./internal/tool/ -run CodeMatch` —
  19 PASS, 1 SKIP (`TestCodeMatchPythonDef`: Python tree-sitter requires
  CGO, by design), 0 FAIL — confirming the pure-Go backend is exercised in
  the no-CGO build.

## Remaining known issues

None integration-caused. The only standing notes are environmental/by-design:
the `graycode-eco` boundary warnings above, and the CGO-only Python
CodeMatch skip under `CGO_ENABLED=0`.
