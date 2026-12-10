# Top20 improve4 batch A: quarantine sidecar, LSP format coverage, curator default-on

Base: `main` @ c99bc5a4. Branch: `feat/improve4-batch-a`.
Source: `/tmp/opencode/top20-audit5.md` candidates 1, 2, 3.

## Item 1 — Quarantine original-reason sidecar (+ promote/remove `--json`)

Evidence: `QuarantineSkill` (`internal/plugin/skill_gate.go`) wrote only
`SKILL.md`; `ListQuarantinedSkills` recomputed lint findings live, so a
lint-rule change rewrote history and approval-denied drafts were labelled
"lint-clean (awaiting approval)".

Approach:

- New sibling file `meta.json` beside every quarantined draft's
  `SKILL.md`. Schema (`plugin.QuarantineMeta`):
  - `reason`: kind — `lint`, `oversize`, `approval-denied`, or
    `missing-approver` (empty only for a direct `QuarantineSkill` call on
    lint-clean content, where no gate reason is known);
  - `error`: the recorded error string, bounded to 512 runes and redacted
    (credential assignments / bearer tokens / `sk-` keys replaced, control
    characters stripped) before writing — never skill content;
  - `source`: the gate caller's source (`SkillGateOptions.Source`),
    bounded/redacted the same way;
  - `staged_at`: RFC3339 timestamp (UTC) of the quarantine write.
- `SaveNewSkillGated`'s quarantine closure now passes the exact kind it
  knows at each exit: gate-blocking (oversize when the content exceeds
  `MaxAutoSkillBytes`, else lint), missing approver, approver error, and
  explicit denial. The exported `QuarantineSkillWithReason(name, content,
  meta)` writes `SKILL.md` + `meta.json`; the legacy `QuarantineSkill`
  delegates with a reason inferred from the content (oversize/lint, or
  empty when lint-clean) so existing direct callers and tests keep working.
- `ListQuarantinedSkills` prefers a valid sidecar (readable, bounded-size,
  known kind): `Reason` is the recorded error, plus new additive JSON
  fields `reason_kind`, `source`, and `quarantined_at` (sidecar timestamp;
  `staged_at` keeps its existing SKILL.md-mtime semantics). Missing,
  corrupt, empty, or unknown-kind sidecars fall back to the previous live
  recomputation (oversize check, then lint), with `reason_kind` inferred
  from that recomputation. Old drafts without `meta.json` keep working.
- Promotion is unchanged: `PromoteQuarantinedSkill(Gated)` still re-lints
  live and never trusts the sidecar; on success it now also removes
  `meta.json` so the emptied draft directory is actually removed (the old
  best-effort `os.Remove(dir)` would have leaked a meta-only directory).
  `RemoveQuarantinedSkill` already removes the whole directory.
- CLI: text list shows the recorded reason (with `source:` when present)
  instead of the awaiting-approval label whenever a sidecar reason
  exists. `promote`/`remove` gain `--json` (same
  `Bool("json", …)` + `MarshalIndent` convention as `list`/`search`/
  `audit`): promote emits `{name, path, promoted:true}`, remove emits
  `{name, path, removed}` (`removed:false` when confirmation is declined).
  Errors still return as errors in both modes; interactive promote prompts
  are unchanged, so `--json` promote pairs naturally with `--yes`.

Tests: sidecar written for each reason kind (lint, oversize,
approval-denied, missing-approver) with source/timestamp; error
bounding/redaction through an approver error; list prefers sidecar over
recomputation; corrupt and missing sidecars fall back; promote still
re-lints a draft whose recorded reason no longer matches content;
promote removes the draft directory including `meta.json`; cmd `--json`
for promote/remove and flag wiring.

## Item 2 — Complete LSP format-on-edit coverage

Evidence: `postWriteLSPFormat` was called only from Write/Edit/MultiEdit;
StructuredEdit, Patch, and SmartCreate never called it. The feature stays
env-gated OFF by default (`REFLECT_LSP_FORMAT_ON_EDIT`); this completes
coverage, not a default flip.

Placements (all post-write, warning-only on failure — the write already
succeeded and is never reported failed):

- StructuredEdit: after `AutoCommit` has consumed the confirmation string
  and before the hierarchy append, mirroring Write/Edit ordering. Ordering
  consequence (same accepted caveat as Write/Edit): the auto-commit
  captures the pre-format content, and the format delta lands in the
  working tree afterwards; likewise the hunkreview after-snapshot (taken
  inside the guarded write) is stale by the formatting delta only.
- Patch: after `ApplyAll`, over exactly the hierarchy seam's file set
  (modified paths whose post-write probe reads as text — deleted and
  binary paths are skipped), appending the per-file notes as one
  aggregated suffix before the hierarchy append. Claim delivery stays
  exactly-once via the existing `appendHierarchyInstructionsForPaths`.
- SmartCreate: after the guarded write, note appended to `out` before the
  binary/hierarchy checks, mirroring Write.

Tests: for each of the three tools, env-on applied note present (Patch:
both files of a two-file patch, deleted file never formatted),
env-off silent (formatter seam never invoked), and formatter failure is a
non-fatal warning with the mutation intact; hierarchy marker still
delivered exactly once alongside the format note.

## Item 3 — Skill-curator usage recording default-on

Evidence: the only `RecordSkillUsage` caller was gated on
`REFLECT_SKILL_CURATOR=1`, so `skills curator run` was a near-noop for
Skill-tool invocations unless the user opted in.

Approach: flip the gate in `internal/tool/skill.go` to the repo's
default-on env-bool convention (mirroring `CompactionTombstoneEnabled`):
unset/empty/unrecognised = record; only explicit
`0|false|no|off` (case-insensitive, trimmed) = skip (kill switch). The
former opt-in spellings (`1|true|yes|on`) remain accepted via the default.
Recording itself is unchanged: best-effort, non-blocking, one small
load-modify-save of `.curator_state.json` per full skill load (L2 `ref`
loads still return before recording, as today), never failing the tool.
README's skill-curator row and the user-guide skills doc now state the
default-on semantics and kill switch.

Tests: gate table (unset/empty/invalid/`1` record; `0`/`false`/`no`/`off`
in any case do not); integration — a Skill invocation with the env unset
writes usage state, `=0` writes nothing, and a broken curator state file
never fails the invocation.

## Out of scope

- Any change to promote-time gating (re-lint/re-approval), quarantine
  collision naming, or draft inertness.
- Flipping `REFLECT_LSP_FORMAT_ON_EDIT` itself to default-on (coverage
  only); re-committing formatted content after an auto-commit.
- Curator lifecycle behaviour (archive/review rules, state locking);
  recording for L2 reference loads.

## Verification

- `go build ./...` — clean.
- `go test ./internal/plugin/ -count=1` — pass (sidecar per-kind,
  bounded/redacted error, prefer-sidecar + promote-re-lints,
  corrupt/missing fallback, promote removes sidecar).
- `go test ./internal/tool/ -count=1` — pass (LSP format applied/off/
  failure for StructuredEdit/Patch/SmartCreate, hierarchy exactly-once,
  curator gate table + recording integration).
- `go test ./cmd/ -count=1` — pass (quarantine list recorded reason,
  promote/remove `--json`, flag wiring).
- `go test ./internal/intelligence/skillcurator/ -count=1` — pass.
- `golangci-lint run ./internal/plugin/ ./internal/tool/ ./cmd/` —
  0 issues; `gofmt -l` clean on touched trees.
