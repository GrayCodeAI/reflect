# Improve batch D: hierarchy triggers for remaining tools + classifier audit surface

Status: Implemented on `feat/improve-batch-d` (base `main` a48f1d9d).
Sources: `/tmp/opencode/top20-audit3.md` candidates 7 and 8; supersedes the
"Other file-touching tools (LS, SmartRead, StructuredEdit, Outline,
CodeSearch, …) still do not trigger" limitation in
`docs/plans/top20-followup-hierarchy-triggers.md`.

## Item 1 — hierarchy triggers for the remaining tools

Same generalized seam as Grep/Glob/Read/Write/Edit/MultiEdit: after a
successful text access, `appendHierarchyInstructions[ForPaths]`
(`internal/tool/hierarchy.go`) appends not-yet-claimed instructions resolved
by `config.HierarchyForPath`, deduped per instruction file per session
through `ToolContext.HierarchyClaim`, formatted once under the shared
32 KiB hierarchy budget. Failures degrade to "append nothing" and never fail
the triggering tool; claims are consumed only on a successful text access
(error/no-op/binary returns leave the claim for a later access).

### Consumer check (structured-output verdicts)

Every tool below was checked for a consumer that parses its result string
back before appending. Verdict for all five: **plain text, model-only
consumer — safe to append**. Evidence:

- `LS` (`ls.go`): newline listing `path:\n<names>`; no parser in tree.
- `SmartRead` (`smart_reader.go`, `SmartReaderTool`): `FormatResult` header
  plus content text. The internal `SmartReader.ReadFile` struct result is
  formatted to text inside `Execute`; nothing parses the formatted string.
- `CodeSearch` (`code_search.go`): fenced text snippets
  (`path:start-end` + ```` ```lang ```` blocks). The structured
  `[]CodeSearchResult` exists only inside `Execute` (from `CodeSearchFn`);
  the returned string is never parsed back.
- `StructuredEdit` (`structured_edit.go`): one-line confirmation
  `Applied N block(s) to …`. The string is also passed verbatim as the
  auto-commit message — the hierarchy append happens strictly after
  `AutoCommit` consumes it, so commit messages are unchanged.
- `Outline` (`outline.go`): line-numbered signature text; no parser.

The one structured-ish consumer in the tree, the `Batch` tool
(`batch.go`), concatenates inner results as text under `## <tool>`
headings, so appended hierarchy text stays inside its tool section and
dedups across the batch through the shared claim — same property the
follow-up triggers doc recorded for Grep/Glob/Write/Edit.

No other tool named in the audit list is missing: LS, SmartRead (distinct
from Read — own `SmartReaderTool`), CodeSearch, StructuredEdit, and
Outline all exist and are registered (`cmd/harness_tool_plugins.go`).

### Per-tool trigger policy

| Tool | Accessed paths | No-trigger cases |
| --- | --- | --- |
| LS (`ls.go`) | Listed regular-file entries (not ignored) whose bounded probe reads as text, ≤ `maxHierarchyTriggerPaths` probes — mirrors Glob, since LS lists names only | Empty listing; binary-only listing; ignored-only listing; directory entries (never probed); error returns. Listing itself unchanged (binary/dir entries still listed) |
| SmartRead (`smart_reader.go`) | The read file, workspace-resolved, on successful text returns — both full-read and range paths | Full-read binary (already an error from `ReadFile`); range-read binary (`ReadRange` does not reject binary, so the bounded probe gates it); missing-file/out-of-range errors |
| CodeSearch (`code_search.go`) | Distinct result paths (post language-filter) whose returned snippet reads as text (`IsBinaryContent` on the snippet — the index holds text chunks, and the snippet is the accessed text; probing a file that may have moved since indexing would only add false negatives) | Unavailable (`CodeSearchFn` nil); search error; no results; language filter excludes everything; binary snippet; empty path. Relative result paths resolve against the session `WorkingDir` inside the seam |
| StructuredEdit (`structured_edit.go`) | The edited path, after a successful mutation of text content (same guard as Write/Edit/MultiEdit, on the post-edit content) | Binary result content; no-block-matched and ambiguous-search errors; read/write failures |
| Outline (`outline.go`) | Files whose outline succeeded as text (single- and multi-file calls aggregate through `appendHierarchyInstructionsForPaths`) | Embedded per-file failures — `outlineOne` returns `"error: …"` / `"error reading: …"` text with a nil error, and those results never trigger (checked explicitly, otherwise a failed outline would consume the claim); binary probes; error returns (outside-root, missing `file_path`, too many files) |

Notes:

- SmartRead/Outline probe the workspace-resolved path
  (`resolveToolPath`), matching how the seam resolves relative paths.
  (Both tools historically open the raw argument; that pre-existing
  behavior is unchanged — only the hierarchy path/probe is resolved.)
- `SmartReaderTool.Execute` now tolerates a nil internal reader (the
  harness registers `&tool.SmartReaderTool{}` with no reader; previously
  that construction would dereference nil in `ReadFile`/`ReadRange`).
  A default reader is substituted for that call.

## Item 2 — classifier audit in `/autonomy audit`

### Problem

Every classifier-stage decision is recorded in a 256-entry ring
(`safety.ClassifierAuditEntry`: time, tool, args SHA-256 hash, verdict,
model id, latency, reason; exported via
`PermissionService.ClassifierAuditRecent`), but nothing in `cmd/` or
`internal/daemon/` called it — operators running the env-gated
auto-approver had no way to see its decisions. That visibility is the
stated prerequisite for any default-on decision.

### Design

Extend the existing audit text at its source so the one `/autonomy audit`
surface picks it up with no handler change:

- `safety.classifierAuditLog.Format(n)` (new, `classifier_auto.go`) mirrors
  `permissionAuditLog.Format`: a `Classifier Audit (last N):` header and
  one line per entry,
  `[15:04:05] <tool> verdict=<v> reason=<r> model=<id|-> latency=<d> args_sha256=<hash>`.
  Empty/nil ring renders `No classifier decisions recorded yet.`
  (mirroring `No permission decisions recorded yet.`).
- `PermissionEngine.ClassifierAuditLog()` (new accessor, mirroring
  `AuditLog()`).
- `PermissionService.AuditLog()` appends the classifier section after the
  permission section (blank-line separated) and returns the combined text.
  The existing `/autonomy audit` case in `cmd/permissions_center.go`
  already displays `AuditLog()`, so it now shows both sections; the
  command help gains an `/autonomy audit` line for discoverability.

Privacy invariant: entries carry only `ArgsHash = SHA256(tool+NUL+argsJSON)`
— raw arguments are never stored on an entry, so the formatted section
cannot leak them by construction. The cmd test seeds a real
classifier-approved `Bash` call whose args contain a secret string and
asserts the full `/autonomy audit` output contains the hash but not the
secret. (The pre-existing permission section above it shows the bounded
`ToolSummary` as before; this change does not alter that section.)

Latency renders with Go's `time.Duration` formatting (`0s` for
non-consulted outcomes such as dangerous-blocked/loop-guard, `1.5ms`-style
for consulted ones); empty model id renders as `-` so columns stay stable.

## Changes

- `internal/tool/hierarchy.go` — trigger-policy comment extended to the
  five new tools. No seam logic change.
- `internal/tool/ls.go`, `smart_reader.go`, `code_search.go`,
  `structured_edit.go`, `outline.go` — hierarchy hooks per the table above.
- `internal/engine/safety/classifier_auto.go`, `permission_engine.go` —
  `classifierAuditLog.Format` + `ClassifierAuditLog()` accessor.
- `internal/engine/permission_service.go` — `AuditLog()` appends the
  classifier section.
- `cmd/permissions_center.go` — `/autonomy audit` help line only (the
  surface itself is inherited from `AuditLog()`).
- Tests: `internal/tool/hierarchy_test.go` (per-tool
  trigger/dedup/skip), `internal/engine/safety/classifier_auto_test.go`
  (Format fields + empty/nil), `cmd/permissions_center_test.go`
  (`/autonomy audit` classifier entries, secret assertion, empty-audit
  messages).

## Tests

- Hierarchy (each tool through public `Execute` with a real per-session
  claim): triggers once (marker count asserted where several files share
  the rule), dedups on repeat, and skips with the claim left unconsumed on
  error/binary/no-op — a later text access in the same session still
  delivers. Detail per tool:
  - LS: empty listing, binary-only, ignored-only, outside-root error.
  - SmartRead: missing-file error, binary full read (error), binary range
    read (success-but-binary); range and full reads both deliver.
  - CodeSearch: unavailable, fn error, empty results, binary snippet,
    language-filtered-out.
  - StructuredEdit: no-match error, binary result; written file bytes
    asserted unchanged by the append.
  - Outline: embedded-error missing file, binary file, outside-root
    error; multi-file call appends exactly once.
  - Cross-tool: LS delivers first; SmartRead, Outline, and StructuredEdit
    do not re-deliver.
- Classifier audit: safety Format shows time/tool/verdict/reason/model/
  latency/hash for consulted and unconsulted entries; empty and nil rings
  render the empty-audit message. `/autonomy audit` (cmd) shows a real
  classifier entry seeded through `ConfigureClassifierAuto` + `CheckTool`,
  asserts the args hash, and asserts a secret string inside the hashed
  args never appears in the output; a fresh session shows both
  empty-audit messages.
- Full runs: `go build ./...`, `go vet` on touched packages, targeted
  `go test` for `internal/tool`, `internal/engine/safety`, `internal/engine`,
  and `cmd` permission/audit tests, `gofmt` clean on touched files.

## Out of scope

- Classifier audit persistence across restarts (audit3 candidate 18) —
  this change surfaces the in-memory ring only.
- Classifier-auto default-on promotion — product decision; this surface
  only makes the decision data visible.
- Other file-touching tools not named in the audit list (e.g. Patch,
  SmartCreate) keep their current no-trigger behavior; they can adopt the
  same seam later if wanted.
- Session-total hierarchy budget remains per instruction file (claim)
  plus per-call formatting budget, as before.
