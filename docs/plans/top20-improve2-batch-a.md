# Improve2 batch A: route Patch/SmartCreate through the guarded-write choke point

Status: Implemented on `feat/improve2-batch-a` (base `main` 0c2907c5).
Source: `/tmp/opencode/top20-audit4.md` candidate 1 (audit3 close-second #13,
still open at `main`).

## Problem

`Write`/`Edit`/`MultiEdit`/`StructuredEdit` write through
`writeGuardedFile` (`internal/tool/path_guard.go`), which fires the
`ToolContext.BeforeFileMutate`/`AfterFileMutate` hooks around the write.
The engine wires those hooks to the hunkreview tracker
(`internal/engine/tool_service.go`), so those tools get true pre-agent
baselines (agent hunks exclude pre-existing user edits) and post-write
shadow snapshots.

`Patch` and `SmartCreate` bypassed that choke point entirely:

- Patch create used `os.WriteFile` (`patch.go` in `Apply`), Patch update
  used `writePinnedFile` (root-pinned but hook-free), and Patch delete used
  bare `os.Remove`. None fired the mutate hooks.
- SmartCreate wrote with bare `os.WriteFile`.

Consequences: Patch/SmartCreate edits were invisible to `/hunks` reject
and to Ship's agent-file set (they fell into the "user dirty" first
commit), and neither tool appended hierarchy instructions (Batch D
explicitly left them behind).

The post-tool fallback cannot fix Patch: `hunkreview.MutatingTools` did
not list `patch`/`smartcreate`, and `PathFromArgs` cannot recover Patch's
targets anyway — its only argument is the whole multi-file `patch`
string. The guarded-write route is therefore the correct fix, not a
`MutatingTools` listing: it captures the real baseline per written file,
per file operation, at the moment of the write.

## Design

### Patch (`internal/tool/patch.go`)

- New internal `applyPatch(ctx, patch)`; exported `Apply(patch)` is kept
  as the `context.Background()` wrapper so existing SDK/test callers
  (which have no `ToolContext`) keep working unchanged.
- When `ctx` carries a `ToolContext` (the production `ApplyAll` path,
  which already validated the path), create/update writes go through
  `writeGuardedFile(ctx, path, data, 0o600)` — hooks fire per written
  file with the workspace-resolved absolute path (`ApplyAll` resolves
  before applying, as before). When no `ToolContext` is attached, writes
  fall back to the pre-existing root-pinned `writePinnedFile`; this is
  only reachable via the exported `Apply` wrapper, since `ApplyAll`
  fails closed on `validatePathAllowed` without a context.
- Delete branch: existence is still checked first (a missing target is
  an error before any hook fires), then `notifyBeforeFileMutate`, the
  existing `os.Remove`, and `notifyAfterFileMutate` on success.
- Semantics preserved: sensitive-path block, `MkdirAll` for creates,
  context-anchored fuzzy hunk resolution computed fully in memory
  *before* any write (a bad hunk therefore captures no baseline and
  leaves the file untouched), reverse-order hunk application, exact
  result strings, sequential multi-file application (an earlier file in
  a multi-file patch that already wrote keeps its captured baseline if
  a later file fails — that write really happened).
- Hierarchy: after `ApplyAll` succeeds, modified paths whose bounded
  probe reads as text (`pathLooksBinary`, the Glob/LS policy) are passed
  to `appendHierarchyInstructionsForPaths` once. Binary results,
  deleted-file-only patches (the path no longer probes as text), and
  error returns never reach the hook, so claims stay unconsumed on
  failure. The confirmation line stays verbatim as the first line; no
  consumer parses it back (only `Batch`, which concatenates inner
  results as text — hierarchy text then dedups across the batch through
  the shared claim, as with the other tools).

### SmartCreate (`internal/tool/smart_create.go`)

- `os.WriteFile` is replaced by
  `writeGuardedFile(ctx, params.Path, []byte(content), 0o600)` with the
  same error wrap. `Execute` already required a `ToolContext`
  (`validatePathAllowed` fails closed without one), so the guarded
  route's re-validation is a no-op in practice.
- All pre-write checks keep their order and therefore capture nothing
  on failure: path resolution/allowlist, template generation,
  nil-creator guard (previously a nil `*SmartCreator` panicked on
  templated extensions; it is now a clean error before any write),
  parent `MkdirAll`, and the already-exists check.
- Hierarchy: after a successful write, non-binary content appends via
  `appendHierarchyInstructions(ctx, path, out)` — the same seam/guard
  as `StructuredEdit`. Templates are text by construction, so this
  fires on normal creates; the empty-content create follows the Write
  tool's treatment of empty (non-binary) content.

### hunkreview (`internal/hunkreview/hunkreview.go`)

- `MutatingTools` gains `patch` and `smartcreate`, following the
  existing wired-and-listed precedent (`StructuredEdit` is both). This
  is an idempotent fallback, not the attribution mechanism:
  `RecordToolResult` already skips files whose baseline the hooks
  captured, and for Patch its `PathFromArgs` extraction is inert (no
  `path` arg), so Patch attribution comes from the hooks alone.
  SmartCreate's entry additionally covers any execution path that
  reaches the post-tool hook without wired mutate hooks.

### Unchanged

- Binary/oversize guards: unchanged. Patch/SmartCreate had no
  file-size gate on write and gain none; the tracker keeps its own
  shadow caps (`copyCapped`), which simply record skipped files.
- No auto-commit/lint/LSP-format behavior is added (Patch/SmartCreate
  had none; LSP format-on-edit for these tools and for StructuredEdit
  remains audit4 close-second #14, out of scope here).
- `Apply`/`ApplyAll` signatures, tool schemas, and result strings are
  unchanged apart from the optional hierarchy suffix.

## Tests

New `internal/tool/patch_smartcreate_guarded_test.go`:

- Patch update on a pre-dirty file (user line edited before the turn,
  agent line patched during it): the real hunkreview tracker wired
  through `ToolContext` hooks lists the file as agent-touched, holds
  baseline (pre-agent) and after (post-write) shadow copies, and its
  hunk set contains only the agent line.
- One multi-file Patch (create + update + delete): all three files are
  hook-captured per file; hunks show the creation, the edit, and the
  deletion.
- Bad diff (unparseable patch, then a hunk that matches nothing):
  errors leave the tracker empty, the file untouched, and a later good
  patch in the same session still attributes correctly.
- SmartCreate: tracker captures absent-before baseline plus the
  after snapshot of the templated file; hunks show the creation.
  Already-exists and nil-creator template failures capture nothing,
  consume no hierarchy claim, and a later good create still delivers.
- Hierarchy (mirroring `hierarchy_test.go`): a Patch touching two `.go`
  files appends the scoped rule exactly once, dedups on the next Patch;
  binary Patch creates and error Patches do not consume the claim.
  SmartCreate appends once and dedups; appends never leak into written
  file bytes.
- Existing Patch/SmartCreate suites (including the context-free
  exported `Apply` tests) pass unchanged.

Runs: `go build ./...`, full `go test ./internal/tool/
./internal/hunkreview/ ./internal/config/`, `gofmt` on touched files.

## Out of scope

- LSP format-on-edit for Patch/SmartCreate/StructuredEdit (audit4
  close-second #14; env-gated feature, separate item).
- Parsing Patch's multi-file argument inside `hunkreview.PathFromArgs`
  — unnecessary once true baselines come from the hooks, and the
  HEAD-fallback baseline would be wrong for pre-dirty files.
- Registering `SmartCreate` in the default tool catalog (it is not
  registered at base; catalog membership is a product decision, and
  this item is plumbing only).
