# Follow-up: Production SkillStore Wiring (top20 P1-7)

Status: Implemented (wiring only; adapter semantics unchanged).
Follow-up to `docs/plans/top20-p1-skills-memory.md`, whose last section
recorded: "`cmd/options.go` currently sets only `Memory`. The adapter is
implemented, gated, and tested end-to-end; wiring it needs a product
decision on paying an LLM call at every complex session end plus an
interactive approver surface — until then distillation stays unwired
rather than ungated."

## Decision

Wire it, but only behind an explicit opt-in with both existing gates
kept intact:

- **Setting `skill_distillation`, default OFF.** New
  `Settings.SkillDistillation` (`*bool`, `internal/config/settings.go`):
  nil/unset = OFF. `REFLECT_SKILL_DISTILLATION` env overrides when set
  to a recognised boolean; unrecognised values fail closed. The field
  is stripped in `projectSafeSettings` (a cloned repo must not opt
  itself into paying an LLM call per complex session and writing
  global skills), merged like `memory_tool`, and exposed through the
  `skill_distillation` setting key (`SettingValue`/`SetGlobalSetting`).
- **Wiring point: `cmd/options.go` `configureSessionStartup`.** Next to
  the existing `Memory` adapter, `skillDistillationStore` (new
  `cmd/skill_distillation.go`) constructs the lifecycle
  `SkillDistillerAdapter` only when the setting resolves enabled;
  otherwise `SessionLifecycle.SkillStore` stays nil and behaviour is
  byte-identical to before (no store, no LLM call, no writes). It is
  never wired for `tools.ssh` workspaces (headless by construction,
  same pattern as auto-commit/hunk tracking), and only through this
  one production composition root — SDK/ACP/batch sessions built via
  `newConfiguredSessionInWorkspace` inherit it.
- **Chat seam:** one bounded, non-streaming `sess.Chat` call (the same
  one-off shape as `skills create`, so it cannot re-enter `Stream`/
  `Finalize`): `MaxTokens: 2048`, 2-minute context timeout, session
  model. `SD` is the stateless `memory.SkillDistiller`; gating and
  persistence remain the adapter's.
- **Cost bound unchanged:** `SessionLifecycle.OnSessionEnd` still
  fires only for successful sessions passing `isComplex`
  (files changed + tools used >= 3, `lifecycle.go`). The setting is
  the second bound: firing costs one capped LLM call, and only for
  users who opted in.

## Approval (deny-by-default, no auto-activation)

The adapter already forces `plugin.SaveNewSkillGated` with
`RequireApproval: true` (lint -> approval -> active write; every block
quarantines the draft under `<state>/skills/.quarantine/<name>/`).
Wiring only supplies the approver:

- `skillApprovalFromAskUser(sess)` resolves the session's interactive
  `AskUserFn` **at decision time** (TUI and print hosts wire it after
  session construction; distillation runs at `Finalize`). The question
  names the skill, shows a bounded preview, and only `y`/`yes`
  approves.
- **No `AskUserFn` (headless batch/daemon/ACP/exec) => deny.** The
  draft goes to quarantine via the existing `SaveNewSkillGated` path
  and can be reviewed/promoted later (`PromoteQuarantinedSkill`); it
  is never active. A nil approver would fail closed the same way, so
  the helper passes the approver through untouched and never defaults
  to allow.
- Autonomy/YOLO does not skip this gate (unlike the `ApprovalGate`
  high-risk tool gate): there is no autonomous approve path for a
  distilled skill — only a human answer through the interactive
  surface activates it. Approver errors also deny and quarantine.

## Verification

- Setting off = no store constructed, chat seam never called, no
  skills dir written (`cmd` `TestSkillDistillationOff_NoStoreConstructed`);
  setting defaults/env/merge/project-safe strip (`internal/config`
  `TestSkillDistillation*`).
- Setting on + approver deny (`AskUserFn` -> `n`, complex fixture
  through production `SessionLifecycle.OnSessionEnd`) = quarantine
  draft present, active skill absent
  (`TestSkillDistillationOn_ApproverDenyQuarantinesNotActive`).
- Setting on + approver allow (`AskUserFn` -> `y`) = active skill with
  workflow, no quarantine (`TestSkillDistillationOn_ApproverAllowActivates`).
- Setting on + no interactive approver (headless) = quarantine, not
  active (`TestSkillDistillationOn_NoApproverQuarantines`).
- Setting on + non-complex session = zero chat calls
  (`TestSkillDistillationOn_SimpleSessionDoesNotFire`), proving the
  `isComplex` cost bound through the wired path. Pre-existing adapter
  gate tests (`internal/engine/lifecycle/distiller_gate_test.go`) are
  unchanged and still cover deny/approve/no-approver at the adapter.
