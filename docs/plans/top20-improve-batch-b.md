# Top20 improve batch B — skills quarantine CLI + hard read-only AI?

Status: Implemented.
Base: `main` @ `a48f1d9d`. Source: `/tmp/opencode/top20-audit3.md` candidates
3 (`reflect skills quarantine` list/promote CLI) and 4 (hard read-only
enforcement for watch-mode `AI?` directives).

## Item 1 — `reflect skills quarantine` CLI

### Problem

Machine-authored skills blocked by the auto-skill gate (lint failure,
approval denied, or no approver in headless runs) are written as inert
drafts under `<state>/skills/.quarantine/<name>/SKILL.md`
(`internal/plugin/skill_gate.go`: `QuarantineSkill`, `SaveNewSkillGated`).
`PromoteQuarantinedSkill` existed, but `cmd/skills_cmd.go` exposed no way
to list, promote, or delete those drafts — a headless user had to move
files by hand.

### CLI surface

New parent command `skills quarantine` (running it with no subcommand
defaults to `list`, mirroring `skills` itself):

```text
reflect skills quarantine [list]
reflect skills quarantine list [--json]
reflect skills quarantine promote <name> [--yes]
reflect skills quarantine remove <name> [--yes]
```

- **list** prints name, draft path, staged time (the `SKILL.md` mtime —
  the only timestamp recorded for a draft), and the *current*
  lint-blocking reason when the draft would still fail the gate. The
  original quarantine reason (lint vs denied vs no-approver) is not
  recorded on disk, so a lint-clean draft is shown as
  `lint-clean (awaiting approval)` rather than inventing a history.
  `--json` emits the same records for scripts.
- **promote** re-lints before asking, then requires approval exactly
  like `SaveNewSkillGated` (lint -> approval -> activate):
  - `--yes` approves without a prompt (still lint-gated);
  - interactive runs prompt via the existing `confirmSkillSave`
    helper (`y`/`yes` only, EOF denies);
  - headless runs (stdin not a TTY, `--quiet`, via `CanPrompt()`)
    without `--yes` refuse: the approver returns an error and the
    draft stays quarantined. There is no auto-promote path.
  A lint failure refuses before any prompt is shown and leaves the
  draft in place.
- **remove** deletes the oldest draft directory for the (sanitized)
  name. Without `--yes` it uses the `confirmDestructive` pattern from
  `skills remove`: interactive confirmation, and in non-interactive
  mode it fails closed with an error and deletes nothing.

### Plugin helpers (`internal/plugin/skill_gate.go`)

- `ListQuarantinedSkills() ([]QuarantinedSkill, error)` — one record
  per draft directory containing a `SKILL.md`, sorted by directory
  name; `Reason` carries the currently lint-blocking findings.
- `ReadQuarantinedSkill(name)` — the oldest draft (`<name>`,
  `<name>-2`, ...) for a sanitized name; shared by promote/remove.
- `PromoteQuarantinedSkillGated(name, SkillGateOptions)` — mirrors
  `SaveNewSkillGated` ordering for an existing draft: re-lint
  (blocking findings return `ErrSkillQuarantined` with the draft
  left in place), approval when `RequireApproval` (nil approver
  fails closed with `ErrSkillApprovalMissing`; denial/error return
  `ErrSkillApprovalDenied`), then `PromoteQuarantinedSkill`, which
  re-lints again before saving the active skill. Unlike
  `SaveNewSkillGated`, a blocked promote does not write a *second*
  quarantine copy — the draft is already quarantined.
- `RemoveQuarantinedSkill(name)` — removes the draft directory
  inside `QuarantineDir()`; names are slug-sanitized first, so
  traversal input cannot escape the quarantine root.

`PromoteQuarantinedSkill` also now removes the emptied draft
directory after a successful promote.

### Verification

- Plugin tests: list (incl. lint-blocked reason and staged time),
  gated promote lint-fail / no-approver / deny, remove + not-found.
- Cmd tests: list formatter, promote with `--yes`, interactive
  approve/deny, headless-without-`--yes` refusal, lint-fail refusal
  even with `--yes`; remove cancelled/confirmed/`--yes`, and the
  real `confirmDestructive` headless refusal (`--quiet`).

## Item 2 — hard read-only enforcement for watch `AI?`

### Problem

`AI?` directives were protected only by prompt text ("do not edit any
files", `cmd/ai_comments.go` `formatDirectivePrompt`). A model that
called Write/Edit or a mutating shell command anyway would succeed.

### Threading point

- `runPrint(text)` is now a thin wrapper over
  `runPrintWithMode(text, mode)`; the empty mode preserves today's
  behavior byte-for-byte for every existing caller (`-p`, `research`,
  watch initial prompt).
- `runAIDirectivePrint` passes `directiveWorkMode(d)`: `WorkModeReview`
  for `Mode == "?"`, and `""` for `AI!` (unchanged).
- Inside `runPrintWithMode`, the mode is applied with
  `sess.SetWorkMode(mode)` **after `prepareSession(sess)`** and before
  `sess.AddUser(text)`/streaming. That placement is load-bearing:
  `newConfiguredReflectSession` sets Act during configuration and
  `prepareSession` may restore a resumed session's saved work mode —
  both run earlier, so the directive's Review mode wins over either.
  The Review system-prompt addon is added dynamically at stream time
  (`workModeSystemAddon`), so building the system prompt earlier does
  not lose it.
- Enforcement is the existing authoritative execution layer, not the
  prompt: `ToolService.workModeRestriction`
  (`internal/engine/work_mode_policy.go`) denies write/delete/exec
  capability tools in Review even if called directly, and Review also
  sets `ReadOnlyBash`, so Bash is limited to the read-only allowlist
  (a mutating command such as `touch` is denied). Read/search tools
  (`Read`, `LS`, `Glob`, `Grep`, read-only `Bash`, ...) stay available,
  which is what an `AI?` answer needs. Model visibility also switches
  to `ReviewModelTools`, but visibility is only discovery — the
  execution restriction is what denies a promoted/direct call.

### Verification

- Cmd tests with fake `Write`/`Edit` recording tools: under the
  `AI?` mode neither fake is ever invoked (output contains the
  read-only denial); under `AI!`/normal print mode both run.
- Real `tool.BashTool`: a mutating `touch` command is denied and
  creates nothing under Review, and succeeds under Act.
- Mapping test: `directiveWorkMode("?") == WorkModeReview`,
  `"!"`/`""` stay empty; applying an empty mode is a no-op so normal
  print runs (including resumed sessions) are unaffected.
- Pre-existing engine tests
  (`TestWorkModeRestrictsExecutionAfterToolPromotion`) already pin
  the policy layer itself; these tests pin the cmd threading.

## Out of scope

- Recording the original quarantine reason in a sidecar metadata file
  (list shows current lint state + staged mtime only).
- Any change to `AI!`, interactive TUI work modes, or `prepareSession`
  resume semantics for non-watch runs.
- JSON output for promote/remove (list only, matching `skills audit`).
