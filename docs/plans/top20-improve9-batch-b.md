# Top20 improve9 batch B — Critic/Shadow Write/Edit checks: DELETE

Source: `/tmp/opencode/top20-audit10.md` candidate 3 (base main 7ead65f0).

## Decision

**Delete, do not wire.** Both `review.Critic` and `branching.ShadowWorkspace`
are vestigial: their only consumers sit in `ToolService.PostProcess` behind
nil-guards that no production code ever satisfies, and the correct versions of
both jobs already run live elsewhere in the engine, in real project context
and with real content. Wiring them "correctly" would mean rebuilding
machinery the codebase already has (`stream_tool_exec.go` pre-edit snapshot +
self-review revert; `validation.LintLoop` + `verifyloop` on real paths) and
then running it twice, one copy strictly inferior.

No behavior changes: the deleted branches never executed in production
(constructors/setters have zero prod callers, verified below), so Write/Edit
outcomes, warnings, and error shapes are identical before and after.

## Evidence

### Zero production callers (grep over the whole tree)

- `review.NewCritic` — definition (`critic.go:25`) + its own test only.
- `LifecycleService.SetCritic` (`lifecycle_service.go:269`) — definition only.
- `branching.NewShadowWorkspace` (`shadow.go:30`) — definition + its own test only.
- `LifecycleService.SetShadow` (`lifecycle_service.go:270`) — definition only.
- `NewLifecycleService` (`lifecycle_service.go:96-113`) sets neither field;
  `configureSessionStartup` (`cmd/options.go:387ff`, beside the
  Reflector/FewShot/AdaptivePrompt wiring at `:516-523`) sets neither.
- `Critic.BuildPrompt`/`ParseVerdict` — test-only (audit10 candidate 6 kept
  them pending this decision; they go with the type).

### Critic: right contract, impossible call site

`PreScreenPatch(originalContent, patchedContent, intent)` (`critic.go:39`)
expects full before/after file contents and returns a `PatchVerdict`;
`ShouldBlock` fires only on `incorrect` with confidence > 0.8 (`:160-165`),
which only the no-change (0.9) and deletes-all (0.95) heuristics reach — the
>75%-shrinkage heuristic sits exactly at 0.8 and never blocks. The `model`
field is stored and returned by `Model()` but never used to call anything;
the doc comment (`:34-38`) says the *caller* is expected to send
`BuildPrompt`'s output to a model — no caller ever did.

Even fed the right arguments, the `PostProcess` site (`tool_service.go:1247`)
cannot work, in three independent ways:

1. **Patched content is wrong.** It passes `output`, the tool *result*
   string (`FileWrite` returns `"Wrote %d bytes to %s"`,
   `internal/tool/file_write.go:144`; `FileEdit` similarly returns
   `"Edited %s (replaced 1 occurrence)..."`).
2. **Original content is wrong.** `readFileContent(p)` at `:1250` runs in
   `PostProcess`, i.e. *after* `ExecuteOne` already mutated the file, so
   "orig" is the post-write content.
3. **Blocking cannot block.** Converting the result to an error after the
   write landed does not restore the file; the "Patch rejected by
   validator" message (`:1255`) would claim rejection while the patched
   content is on disk. A deletes-all write would additionally hide the data
   loss behind that message.

Fixing this means capturing pre-edit content before execution and reverting
on reject — which already exists, live, in `stream_tool_exec.go:247-301`:
it snapshots `preEditContent` *before* `ExecuteOne`, reads the real new
content after, runs `ReviewBeforeWrite` (`self_review.go:41`, a real model
call comparing old/new/intent — the design `Critic.BuildPrompt` only ever
described), and on rejection restores the original (or removes a newly
created file) before marking the result an error. That is the correctly
ordered, correctly fed version of the Critic, already in the tree and
gated on `ChatLLM() != nil` + `shouldSelfReview`.

(Tool arg shapes were checked as the brief requires — Write carries
`content` (`FileWriteInput.Content`), Edit carries `new_str`/`new_string`
(`FileEditInput`) — but feeding those at this site fixes only defect 1 of 3
and still duplicates the live self-review.)

### Shadow: a strictly worse copy of live lint/verify loops

`ValidateEdit(originalPath, newContent)` (`shadow.go:46`) expects the full
new file content, writes it under its basename into a fresh temp dir, and
runs `go vet ./...` (with a synthetic `go.mod`), `py_compile`, or
`npx tsc --noEmit` there, returning `[]ValidationError` that the consumer
appends as warnings. Defects by design:

- **Isolation breaks fidelity.** A single file copied out of its module
  cannot resolve project/sibling imports, so real project files produce
  false vet/tsc errors; the live loops run on the real path in the real tree.
- **No timeout.** Shadow's validators use bare `exec.CommandContext`
  background contexts; the duplicates in `engine/validate.go` carry a 5m
  `validatorTimeout` and `LintLoop.RunLint` a 30s timeout.
- **No lifecycle owner.** `NewShadowWorkspace` mkdtemps a dir only `Close()`
  removes; sessions have no Close, so per-session construction leaks a temp
  dir per session, and a shared process workspace collides on basename
  (`filepath.Join(tempDir, base)`) for same-named files in different dirs.
- **Toolchain-absence handling missing** for Go/Python (raw output becomes
  a warning), unlike `validate.go`'s `validatorUnavailable`.
- **Cost:** a `go vet ./...` / `npx tsc` subprocess per Write/Edit, on top
  of the live checks.

The job is already covered live, three ways: `validation.LintLoop`
(constructed enabled in `NewSessionWithClient`, `session.go:357`, consumed
in `PostProcess` on the real file with a per-file reflection cap),
the opt-in `verifyloop` post-edit cycle (settings `auto_lint`/`auto_test`,
project-discovered checks), and the integration pipeline's post-tool lint
plus the file tools' own `postWriteLint`. Note `engine.ValidateFile`
(`validate.go`) is yet another test-only duplicate of the same validators;
it is *not* deleted here (outside this item's scope — candidate-6 style
hygiene), flagged for that bundle.

## Deletions

- `internal/engine/review/critic.go` + `critic_test.go` — `Critic`,
  `NewCritic`, `PatchVerdict`, `PreScreenPatch`, `BuildPrompt`,
  `ParseVerdict`, `ShouldBlock`, `truncateForPrompt`.
- `internal/engine/branching/shadow.go` + `shadow_test.go` —
  `ShadowWorkspace`, its `ValidationError`, validators and parsers.
- `internal/engine/lifecycle_service.go` — `critic`/`shadow` fields,
  `SetCritic`/`SetShadow`, `Critic()`/`Shadow()`, now-unused `review`
  import, header comment words.
- `internal/engine/tool_service.go` — both dead `PostProcess` blocks
  (former `:1247-1271`). No replacement: the consumers are gone, so nothing
  is fed the result string any more.
- Comment/doc references: `session.go` accessor map (Critic/Shadow lines),
  `engine.go` `readFileContent` comment (now only the self-review snapshot
  uses it), `docs/session-decomposition.md` LifecycleService "Owns" list.
  Historical plan docs (`top20-improve8-batch-d.md` etc.) are left as-is.

## Verification

- `go build ./...`
- `go test ./internal/engine/ -run 'Critic|Shadow|ToolService'` — the
  Critic/Shadow tests are deleted with their types; ToolService suites must
  stay green (proving Write/Edit post-processing is unchanged).
- Grep proof: zero remaining references to `PreScreenPatch`,
  `ShadowWorkspace`, `NewCritic`, `SetCritic`, `SetShadow`, `ValidateEdit`
  (branching), `Critic()`, `Shadow()` in Go sources.
- `gofmt` on touched files.
