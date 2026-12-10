# Follow-up: hierarchy triggers from Grep/Glob/Write/Edit

Status: Implemented on `feat/hierarchy-tool-triggers` (base `main` ead63a6d).
Supersedes the "Grep/Glob/Write/Edit accesses do not trigger loading"
limitation recorded in `docs/plans/top20-p1-instruction-hierarchy.md` and
listed as a remaining follow-up in `docs/plans/top20-integration.md`.

## Problem

P1-3 delivered paths-scoped rules and subtree `AGENTS.md` instructions
on demand only through the Read tool (`FileReadTool` →
`internal/tool/hierarchy.go`). A session that discovers or creates files
via Grep, Glob, Write, or Edit without ever Reading them never received
the applicable instructions, even though those tools access exactly the
paths the hierarchy scopes by.

## Decision: extend the existing result-append seam, do not add a new one

All triggers deliver through the one model-visible channel every tool
already has — its result string — claiming through the existing
per-session seam:

- Resolution: `config.HierarchyForPath` (`internal/config/hierarchy.go`),
  unchanged. Scoped-rule matching, subtree chain, `@import` approval,
  startup exclusion, and per-file caps all behave as they do for Read.
- Dedup: `ToolContext.HierarchyClaim`, supplied per session by
  `engine.ToolService.claimHierarchyInstruction`
  (`internal/engine/tool_service.go`), unchanged. True once per
  instruction file per session (per `ToolService` instance); nil means
  "always emit" for direct tool calls and unit tests.
- Append: `appendHierarchyInstructionsForPaths` in
  `internal/tool/hierarchy.go` (the single-path
  `appendHierarchyInstructions` used by Read now delegates to it).
  It aggregates claimed files across all accessed paths of one call,
  dedupes them within the call, formats once with
  `config.FormatLoadedInstructions(..., config.DefaultHierarchyBudgetBytes)`,
  and appends `"\n\n" + text` after the tool's own result.

### Why appending to Write/Edit results is safe here (harm analysis)

Write/Edit/MultiEdit were the risky cases, so their outputs were checked
before choosing this seam:

- Their results are plain-text one-line confirmations
  (`Wrote N bytes to <path>...`, `Edited <path> (replaced 1 occurrence)...`,
  `Applied X/Y edit(s) to <path>...`), not JSON or any other structured
  payload. No code in the tree parses these strings back (the producers
  in `file_write.go`/`file_edit.go`/`multiedit.go` are the only places
  the formats appear); the only consumer is the model.
- The append happens after the confirmation line (including lint/format
  notes), separated by a blank line, and the block is headed
  `Hierarchy instructions (<instruction path>):`, so the original result
  stays verbatim as the prefix and the instructions are unambiguously
  separate from it.
- The append never touches the file on disk: it only extends the
  returned string. Tests assert the written/edited bytes are unchanged.
- Batch (read-only fan-out) concatenates inner results as text under
  `## <tool>` headings, so appended hierarchy text stays inside its
  tool section and dedups across the batch through the shared claim.

Alternatives considered and rejected:

- A new engine-side queue that injects claimed instructions into the
  next system/context turn: no such queue exists on `ToolContext`, and
  building one means new session-state plumbing plus next-turn timing
  semantics. The result append needs neither and reaches the model in
  the same turn.
- Claiming without appending (consume silently on Write): the model
  would never see the instructions, which defeats the trigger.
- Pre-write delivery: impossible in-band — a tool's result only exists
  after it runs. Write/Edit triggers therefore benefit *subsequent*
  operations in the session; they cannot retroactively gate the write
  that triggered them. (Gating writes themselves belongs to the
  permission/spec pipeline, not instruction delivery.)

### Grep/Glob results

Both are plain text as well (match listing / file listing with
truncation and skipped-file notes). The hierarchy block is appended
after those notes, so the notes stay attached to the listing they
describe. Grep's own output bound (32 KiB) applies to the listing
before the append; the append adds at most the shared hierarchy
budget, once per instruction file per session.

## Trigger policy per tool

| Tool | Accessed paths | No-trigger cases |
| --- | --- | --- |
| Read (unchanged) | The read file, text returns only | Binary/image returns (never reach the hook); every error return |
| Grep (`grep.go`) | Distinct files with ≥1 match, first-seen order | No matches; binary/oversized/unreadable files (skipped during scan, never match); invalid regex, cancelled, and other error returns |
| Glob (`glob.go`) | Matched paths whose bounded probe reads as text | No matches; binary-looking matches (see below); error returns. The listing itself still includes binary matches |
| Write (`file_write.go`) | The written path, after a successful write | Binary content; every error return (path denied, protected, credential, mkdir/write/rename failures) |
| Edit (`file_edit.go`) | The edited path, after a successful replacement | Binary result content; every error return (missing file, `old_str` not found/duplicated, credential, failed backup/write) |
| MultiEdit (`multiedit.go`) | The edited path, when ≥1 edit applied | No-op result (0 applied); binary result content; error returns |

Notes on the non-obvious cases:

- **Glob probing.** Glob never opens files for its result, so to honor
  "binary results do not trigger" it probes each candidate with
  `pathLooksBinary`: open, require a regular file, read at most 8 KiB
  (`hierarchyBinaryProbeBytes`, mirroring `IsBinaryContent`'s probe),
  classify with `IsBinaryContent`. Any probe failure counts as binary
  (no trigger) — this only gates delivery, never the listing. Probing
  stops after `maxHierarchyTriggerPaths` (64) probes per call.
- **Grep needs no probe.** `grepFile` already skips binary files before
  scanning, so matched files are known text.
- **Write/Edit binary guard** checks the content actually written /
  resulting content with `IsBinaryContent`, so a binary write still
  succeeds normally, it just delivers no instructions.

## Bounds

- Per call: the formatted hierarchy block is capped at
  `config.DefaultHierarchyBudgetBytes` (32 KiB) total, aggregated across
  all accessed paths of the call — not per path.
- Per instruction file: the existing 8 KiB cap in
  `config.prepareHierarchyFile` applies before `@import` expansion, and
  the block header/truncation marker are the only additions.
- Per session: `HierarchyClaim` admits each instruction file once, so
  total hierarchy delivery per session is bounded by the set of
  distinct applicable instruction files, regardless of how many
  Grep/Glob/Write/Edit calls access matching paths. Within one call a
  file applicable to several accessed paths is also emitted exactly
  once (in-call dedup, independent of the claim).
- Work: at most `maxHierarchyTriggerPaths` (64) distinct accessed paths
  are consulted per Grep/Glob call, and at most 64 Glob probes (8 KiB
  each). Paths past the cap do not trigger on that call; a later
  narrower Grep/Glob or a Read still can. This is a best-effort
  opportunistic trigger, with Read remaining the canonical path.
- Budget truncation keeps the pre-existing Read semantics: files are
  claimed as they are collected, so a file whose text falls beyond the
  32 KiB budget truncation marker is claimed but not fully shown. This
  only occurs when one call's applicable hierarchy exceeds 32 KiB.
- Failures degrade to "append nothing": no tool context, no working
  directory, unreadable instruction files, and probe errors never fail
  the triggering tool.

## Changes

- `internal/tool/hierarchy.go` — generalized the Read-only helper into
  `appendHierarchyInstructionsForPaths` + `claimedHierarchyInstructions`
  (multi-path aggregation, in-call dedup, path cap, extracted
  `hierarchyImportApprover`), added `pathLooksBinary`. Read behavior is
  unchanged (single path, same budget, same claim order).
- `internal/tool/grep.go` — trigger on distinct matched files after
  notes are appended.
- `internal/tool/glob.go` — trigger on matched, text-probing paths
  (≤64 probes); listing unchanged.
- `internal/tool/file_write.go`, `internal/tool/file_edit.go`,
  `internal/tool/multiedit.go` — append after the confirmation line on
  successful text mutations only.
- `internal/tool/tool.go`, `internal/engine/tool_service.go` —
  doc-comment updates only: `HierarchyClaim`/`claimHierarchyInstruction`
  now serve all six hooks. No logic change in the engine; the claim is
  already wired into every per-call `ToolContext`.
- `internal/tool/hierarchy_test.go` — new tests (below).
  `internal/config/hierarchy.go` is unchanged.

## Tests

New tests in `internal/tool/hierarchy_test.go`, each tool exercised
through its public `Execute` with a real per-session claim:

- Grep: triggers on match (once, even when two matched files share the
  rule); dedups on repeat; no trigger (and claim not consumed) on
  no-match, invalid-regex error, non-matching-extension match, and
  binary-only match — a later text match still delivers.
- Glob: triggers on text match (once across two matched files);
  dedups on repeat; no trigger (claim not consumed) on binary-only
  match, no-match, and outside-root error.
- Write: triggers after write (confirmation prefix verbatim, file bytes
  on disk unchanged); dedups on repeat; no trigger (claim not
  consumed) on binary content and outside-root error; appended block
  stays within the 32 KiB hierarchy budget for an oversized rule file.
- Edit: triggers after replacement (prefix verbatim, disk unchanged);
  dedups on repeat; no trigger (claim not consumed) on binary content
  and missing-`old_str` error.
- MultiEdit: no trigger on the 0-applied no-op result; triggers on
  success; dedups on repeat.
- Cross-tool: Grep delivers first in a session; subsequent Write, Glob,
  and Read of the same file do not re-deliver (one shared claim).
- Pre-existing Read hierarchy tests (scoped rule + dedup, subtree
  `AGENTS.md`) cover the unchanged Read seam.

## Verification

- `go build ./...` — clean.
- `gofmt -l` on touched files — clean.
- `go test ./internal/tool/... ./internal/config/... ./internal/engine/ -count=1`
  — pass (`internal/tool` 15.083s, `internal/config` 1.723s,
  `internal/engine` 15.154s on the final verification run; the engine
  package ran in full, not scoped. Hierarchy tests also run individually
  via `go test ./internal/tool/ -run Hierarchy -count=1 -v`.)

## Out of scope / remaining limitations

- Write/Edit delivery is necessarily after the fact (see harm analysis);
  instructions learned from a first write apply from the next access on.
- The 64-path/64-probe caps make Grep/Glob triggering best-effort for
  very large result sets; Read remains canonical.
- Other file-touching tools (LS, SmartRead, StructuredEdit, Outline,
  CodeSearch, …) still do not trigger hierarchy delivery; they can adopt
  `appendHierarchyInstructions[ForPaths]` the same way if wanted.
- Session-total hierarchy budget remains per instruction file (claim)
  plus per-call formatting budget, as before.
