# P1-6: Workspace interface + fan-out hardening (G07+G16)

Status: Implemented (this branch; workspace/package tests green — see Verify below)
Source: Harbor/OpenHands/dsh Workspace/ExecWorld seams (environment/workspace
concepts only); Cursor worktree setup hook + best-of-N compare-only fan-out.
Report: `reports/Top harness features for Reflect.md` (P1-6, lines 340–349);
audit: `research_notes/Top harness features for Reflect/reflect_audit.md`
(harness-profile seam §3/§7, fan-out §6).
Existing: harness profiles approximate the seam (`shell.sandbox`/`shell.e2b`/
`tools.ssh`, `cmd/harness_profile.go:122-124`); no single Workspace interface.
`reflect exec --fanout` shipped (`cmd/exec.go:863-983`): N sequential isolated
worktrees, branches/worktrees kept, plain-text comparison lines — but no
diffstat, no verify evidence, no ranked recommendation, no conflict check,
and apply left as an unqualified `git merge` hint. Mission/EngineWorker
creates worktrees with no setup hook (`internal/multiagent/worker.go:327`).
Decision: Adopt-host (extend). New `internal/workspace` package with a
`Workspace{Exec,Upload,Download,Start,Stop,List,Stat}` interface and a sole
v1 `LocalWorkspace` impl behind path confinement (mirroring
`internal/tool/path_guard.go` guardedAbs + within-root checks) and an optional
caller-supplied exec guard. Docker/SSH/E2B impls are explicitly deferred:
`shell.sandbox`/`shell.e2b` stay BashTool backends as-is; `profileWorkspace`
returns LocalWorkspace only for the default/`shell.settings` shell and an
honest error otherwise. Worktree setup hook: `.reflect/worktree.setup.sh` in
the worktree (checked-in) or, failing that, in the source repo root — chosen
over a settings key because it travels with the repo and is discoverable;
executed in fan-out and mission worktrees after creation, timeout-bounded
(default 2m, `REFLECT_WORKTREE_SETUP_TIMEOUT`), output captured, failure or
symlink-escape blocked → warn + continue (a broken setup script never kills
the run; the agent sees the worktree as-is). Best-of-N compare view:
structured per-candidate report (diffstat vs base from the candidate
worktree, verify result when `--fanout-verify-cmd` is set, token counts,
plan-apply method/conflicts via read-only `git merge-tree`), deterministic
recommendation heuristic with per-candidate evidence, `HumanRequired` always
true. Apply is fast-forward (`git merge --ff-only`) or cherry-pick of the
branch's commits onto HEAD only — never a merge commit, never automatic:
`--fanout-apply-branch <branch>` performs exactly one explicit human-picked
apply; conflicting candidates yield a blocked plan + `ErrHumanRequired` with
HEAD untouched.
Scope: `internal/workspace` (interface, Local impl, setup hook, compare/
apply), wiring in `cmd/exec.go` fan-out + `cmd/harness_shell.go`
`profileWorkspace` seam + mission `EngineWorker` setup hook.
Verify: `go build ./...`, Workspace conformance + confinement escape
(`../` and symlink) tests, setup-hook marker test, compare golden-format
test, no-auto-merge conflict test (blocked plan, HEAD unchanged),
cherry-pick/fast-forward apply tests, `gofmt` clean.
