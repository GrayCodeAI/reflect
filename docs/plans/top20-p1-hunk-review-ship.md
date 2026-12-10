# P1-4: Shadow-git checkpoints + agent-hunk review + Ship

Status: Implemented (verified: `go build ./...`, vet, gofmt clean, full `internal/hunkreview`, `internal/features/workspace`, `internal/config`, `internal/tool`, `internal/engine`, and `cmd` test suites pass)
Source: Cline shadow git checkpoints (concept), Zed agent-panel hunk review (concept), Aider commits (concept), Amp `Reflect-Session:`-style trailer (concept) — behaviors only, no code copied. Report: `reports/Top harness features for Reflect.md` (P1-4, G11/G12/G34); audit: `research_notes/Top harness features for Reflect/reflect_audit.md` §4/§9.
Existing: session checkpoints at `internal/session/checkpoint.go:46-195` (whole-file/message snapshots, not per-turn agent-attributed); file-edit backups at `internal/tool/backup.go:113` (`UndoLatest`, whole-file, not hunk-scoped); `/diff` working-tree only (`internal/features/workspace/diff.go`); `/commit` prompted the model to run git itself (`cmd/chat_subcommand_commit.go`); `SmartCommit` name exists only in docs — the real reuse points are `tool.GenerateCommitMessage` (Conventional generator + rule-based fallback, `internal/tool/git_commit.go:182`, `smart_commit.go:54`) and the `AutoCommit` opt-in setting (`settings.AutoCommit`, default nil/off).
Decision: Adopt-host (G11+G12+G34).

## What was built

- **Per-turn agent patch set** (`internal/hunkreview`): a `Tracker` captures each
  touched file's pre-agent content (baseline) at first touch in the turn and
  the post-edit content (after/) after each write. Agent hunks are the
  baseline→current diff, so the user's pre-existing edits in the same file are
  excluded from the agent set and preserved on reject. Capture paths:
  tool-layer `Before/AfterFileMutate` hooks (`internal/tool/path_guard.go`
  `writeGuardedFile` choke point + `file_write.go` rename site) wired from
  the engine `ToolService`, plus post-tool `RecordToolResult` attribution for
  other mutating tools (HEAD baseline fallback). Baseline capture extends —
  does not duplicate — the `checkpoint.go`/`backup.go` mechanisms.
- **Shadow snapshots**: file copies under user state
  (`storage.StateDir()/shadow/<sessionID>/turn-N/{baseline,after,manifest.json}`),
  never in the repo tree. Size-guarded (10 MiB/file, 256 MiB/turn defaults);
  oversize files, budget overflow, and symlinks are skipped and recorded in
  the manifest. UX copy (`hunkreview.BlindSpotNotice`, shown by `/hunks`,
  `/diff checkpoint`, and the picker) discloses: shell side effects are
  irreversible and symlinks are skipped. `RestoreBaseline` restores agent
  files to baseline (refusing symlink destinations).
- **Hunk picker** (`/hunks`, alias `/review-hunks`): keyboard TUI overlay listing
  agent hunks (file, header, +/− counts, decision) with a patch preview;
  ↑/↓ or j/k navigate, `a` accept, `r` reject (single-hunk `git apply --reverse`;
  conflict → surfaced error, both versions kept), `A` accept all, Enter/Esc/q
  close. Activity-group headings for edit groups now hint `/hunks`.
- **`/diff` bases**: `/diff [head|staged|checkpoint|<rev>]` (default unchanged;
  explicit revisions validated — no flag-like bases).
- **Ship trio** (`/commit [message...]`, `hunkreview.Ship`): commits dirty files
  outside the agent patch set first (separate commit, no trailer), then the
  agent files with a `Reflect-Session: <sessionID>` trailer. A file both
  pre-dirty and agent-edited belongs to the agent set (its baseline contains
  the user's edit), so no user change is destroyed. Auto-ship at successful
  turn end is opt-in (`settings.ship_auto_commit`, `/auto-ship on|off|status`),
  default off; repo-supplied project settings cannot enable it.
  With no tracked agent files, `/commit` keeps the historical model-prompt flow.

## Deviations / limits

- Shadow is file-copy, not a private git repo (simpler, per task choice); shell
  side effects (Bash) refresh known files' after/ copies but cannot be
  attributed or reverted — disclosed in UX copy.
- Tools without the file hooks that first touch a pre-dirty file get a HEAD
  baseline (their "agent hunk" may then include the user's same-file edit);
  the three native file tools capture the true pre-edit baseline.
- Accept is a recorded decision (state only); reject is the only operation
  that mutates the working tree besides Ship.

## Verification

- `go test ./internal/hunkreview/` — hunk-reject-preserves-user-edit (same file,
  user line A / agent line B), shadow restore, large-file/symlink skips,
  tool-result attribution, conflict-keeps-both, parse.
- `go test ./internal/hunkreview/ -run TestShip` — dirty-first ordering:
  user commit (HEAD~1, only user file, no trailer) before agent commit
  (only agent file, `Reflect-Session:` trailer); nothing-to-ship; agent-only.
- `go test ./internal/features/workspace/ -run Diff` — bases + flag rejection.
- `go test ./cmd/ -run TestHunkPicker` — picker `r`/`a` keys end-to-end.
- `go test ./internal/engine/ -run TestHunkTrackingWiring`,
  `./internal/config/ -run TestShipAutoCommitSettingMergeAndValue`.
