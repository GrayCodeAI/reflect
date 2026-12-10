# Top20 improve2 batch D: pure-Go CodeMatch Go nodes + cross-agent `/context` + quota history archive

Base: `main` @ 0c2907c5. Branch: `feat/improve2-batch-d`.
Source: `/tmp/opencode/top20-audit4.md` candidates 5, 6, 8 (7 assessed, skipped — see below).

## Item 1 — Pure-Go CodeMatch: more Go node types (audit #5, M)

Evidence (audit #5):

- The pure-Go (`CGO_ENABLED=0`, `go/ast`) CodeMatch dialect supported only the
  original 16 node types (`internal/tool/code_match_go_query.go`);
  `import_declaration` and `assignment_statement` were documented unsupported
  examples, so identical queries worked in cgo builds but errored in release
  builds.
- Field names verified against the vendored tree-sitter-go grammar
  (`tree-sitter-go@v0.25.0/src/node-types.json`, cross-checked against the
  bundled `go-tree-sitter` grammar symbols, which is what the cgo build
  actually links): `import_declaration`/`import_spec` (`name`, `path`),
  `assignment_statement` (`left`, `right`, `operator`), `short_var_declaration`
  (`left`, `right`), `var_declaration`/`const_declaration` with `var_spec` /
  `const_spec` children (**not** `value_spec`), `composite_literal`
  (`type`, `body`), `func_literal` (`parameters`, `result`, `body`),
  `expression_statement`, `binary_expression`.

Approach (validation stays compile-time and honest — unsupported nodes/fields
error before any file is walked, never a silent empty result):

- Extend the three pure-Go tables in lockstep:
  `supportedGoQueryNodes` / `supportedGoQueryFields` (`code_match_go_query.go`)
  and the matcher (`nodeKindMatches` / `candidateNodes` / `fieldTargets` /
  `childCandidates` in `code_match_nocgo.go`), aligning field names with the
  tree-sitter grammar so identical queries work in both builds.
- New supported node types: `import_declaration`, `import_spec`,
  `import_spec_list`, `var_declaration`, `const_declaration`, `var_spec`,
  `var_spec_list`, `const_spec`, `assignment_statement`,
  `short_var_declaration`, `composite_literal`, `literal_value`,
  `literal_element`, `keyed_element`, `func_literal`, `expression_list`,
  `argument_list`, `expression_statement`, `binary_expression`,
  `unary_expression`, `index_expression`, `slice_expression`,
  `type_assertion_expression`, `parenthesized_expression`, `return_statement`,
  `defer_statement`, `go_statement`, `block`,
  `interpreted_string_literal`, `raw_string_literal`, `int_literal`,
  `float_literal`, `rune_literal`, `true`, `false`, `nil`, `iota`.
  (`string_literal` remains as the legacy alias accepted by the pure-Go
  dialect; the cgo grammars name those nodes `interpreted_string_literal` /
  `raw_string_literal`.)
- Field coverage: `import_spec{name,path}`; `assignment_statement{left,right}`;
  `short_var_declaration{left,right}`; `var_spec{name,type,value}`;
  `const_spec{name,type,value}`; `composite_literal{type,body}`;
  `keyed_element{key,value}`; `func_literal{parameters,result,body}`;
  `binary_expression{left,right}`; `unary_expression{operand}`;
  `index_expression{operand,index}`; `slice_expression{operand,start,end,capacity}`;
  `type_assertion_expression{operand,type}`; `call_expression{function,arguments}`
  (arguments added); `function_declaration`/`method_declaration` gain `body`,
  and their `result` resolution now also accepts the single-result spelling.
  One bundled-grammar divergence found empirically: the tree-sitter-go
  version actually linked into cgo builds has **no** `key`/`value` fields on
  `keyed_element` (v0.25's node-types.json lists them; the bundled grammar
  gives it unfielded `literal_element` children, and a `key:` query fails to
  compile there). The canonical both-builds spelling is therefore the
  unfielded `(keyed_element (literal_element ...) (literal_element ...))`;
  the pure-Go matcher additionally accepts `key:`/`value:` as a convenience.
  `operator` fields are deliberately **not** whitelisted: they are anonymous
  tokens in tree-sitter, and this dialect rejects quoted/anonymous tokens
  everywhere — asking for `operator:` is an honest compile-time error naming
  the supported fields.
- `value_spec` is deliberately **not** supported: tree-sitter-go has no such
  node (that shape is from other grammars); it errors as an unsupported node
  type rather than silently matching `var_spec`/`const_spec`.
- List-valued grammar fields (`left`/`right` of assignments, `value` of specs,
  `body` of composite literals, call `arguments`) are `expression_list` /
  `literal_value` / `argument_list` nodes in tree-sitter, while `go/ast`
  holds flat `[]ast.Expr` slices. The pure-Go matcher synthesizes those list
  nodes (positional `ast.Node` wrappers) as field targets, **and** also offers
  the individual elements as targets, so both the tree-sitter spelling
  (`left: (expression_list (identifier) @x)`) and the direct spelling
  (`left: (identifier) @x`) match in pure-Go builds, while the
  tree-sitter spelling matches identically in cgo builds. `keyed_element`'s
  `key`/`value` get the same dual treatment (`literal_element` wrapper plus
  the raw expression), matching the grammar where they are `literal_element`
  nodes. `var_spec` vs `const_spec` (both `*ast.ValueSpec` in `go/ast`) are
  distinguished by their parent declaration in candidate collection and in
  `childCandidates` (a `const_spec` pattern under `var_declaration` matches
  nothing, and vice versa).
- `expression_statement` is removed from the python/typescript marker table:
  it is a Go node in this dialect (`*ast.ExprStmt`); non-Go languages are
  still rejected before compilation in pure-Go builds.
- Block-wrapped statement families (`if_statement`, `for_statement`,
  switch/select/case forms) stay unsupported and error honestly: their
  tree-sitter shapes involve `block`/`statement_list`-family wrappers whose
  parity across grammar versions is not settled here (the bundled grammar
  has no named `statement_list`); `block` itself is supported so
  `func_literal`/`body:` patterns work.
- Update the supported-pattern documentation in the tool description/schema
  (`code_match.go`) and the dialect header comment. `backend_status` does not
  enumerate node types, so it is unchanged.

Tests: `!cgo` unit tests per new node family (pattern from
`code_match_nocgo_test.go`), shared both-builds query tests in
`code_match_test.go` pinning field-name parity for the tree-sitter spellings,
negative tests (`value_spec`, `operator:` field, unknown nodes error at
compile time). Baseline: `CGO_ENABLED=0 go test ./internal/tool/ -run CodeMatch`
green before and after.

## Item 2 — List cross-agent instruction files in `/context` (audit #6, S/M)

Evidence (audit #6):

- The startup prompt appends cross-agent files (`CLAUDE.md`, `GEMINI.md`,
  `.cursorrules`, copilot, crush — `loadCrossAgentInstructions` in
  `internal/config/config.go`), silently truncating each to 10 KiB
  (`maxAgentsMDSize`), but Batch A's `InstructionInventory`
  (`internal/config/inspector.go`) has no cross-agent field, so `/context`
  hides files that are actually injected, including the truncation.

Approach (inspector-only phase; prompt bytes unchanged):

- Refactor the cross-agent loader to return records
  (`CrossAgentInstruction{Path, Name, Format, Bytes, InjectedBytes, Truncated, Content}`):
  `Bytes` is the on-disk size, `InjectedBytes` the post-cap size actually
  injected, `Truncated` marks the silent 10 KiB cap. The existing
  `[]string` loader becomes a thin wrapper mapping records to their formatted
  `Cross-agent instructions (<name>):\n<content>` text, so prompt output is
  byte-identical.
- Add `CrossAgent []CrossAgentInstruction` to `InstructionInventory`, populated
  by the **same** loader call the prompt path makes
  (`loadCrossAgentInstructionRecords(cwd)` → `LoadSettings()` +
  format gates), and have `BuildDeferredContextWithDirs` consume
  `inventory.CrossAgent` directly — prompt and inspector share one record
  source and cannot drift.
- Render a `Cross-agent instructions (loaded at startup):` section in
  `FormatInstructionInventory`: path, original byte count, format, and a
  `truncated (injected N bytes)` flag when the cap bit. Files whose format is
  disabled via `Settings.InstructionFormats` are omitted because the loader
  skips them entirely.
- Folding cross-agent bytes into the 32 KiB instruction total is a separate
  prompt-behaviour change and is explicitly **not** bundled (audit note).

Tests: fixture-repo inventory test (CLAUDE.md present → listed with byte
counts; oversize CLAUDE.md → `Truncated`, injected = 10 KiB, inspector line
carries the truncation mark; prompt cross-check that the capped content — and
not the over-cap tail — is what `BuildDeferredContextWithDirs` injects), plus
existing format-toggle coverage at the records level.

## Item 3 — Archive expired quota buckets before pruning (audit #8, S/M)

Evidence (audit #8):

- Quota window rotation prunes expired buckets at three sites in
  `internal/engine/usage_limits.go`: `bucketLocked` (~693) and
  `syncCounterLocked` (~718) on persisting paths, and `Counter` (~804) on the
  read path (in-memory only). Per-window totals (tokens/cost/requests/alerts
  fired) are simply lost when a bucket expires.

Approach:

- Single `pruneExpiredLocked(scope, key, c, keepKey)` helper used by the two
  **persisting** prune sites (`bucketLocked` via `Record`, and
  `syncCounterLocked` via `saveLocked` on `Record`/`Reset`). Before deleting,
  it appends one JSON line per expired bucket to the sibling history file
  `<quota path>-history.jsonl` (e.g. `usage_quotas.json-history.jsonl` in the
  state dir alongside `usage_quotas.json`, created `0600`, `O_APPEND`, one
  bounded write per prune — the archive is never read back or rewritten).
  Record shape: `{scope, key, bucket_start (unix-nanos), tokens, cost_usd,
  requests, alerts_fired[]}` with alerts sorted for determinism; expired
  buckets are processed in sorted key order.
- The read-rotation path in `Counter` stays archive-free (no writes on read):
  it keeps its in-memory-only delete. Consequence, accepted by design: if a
  read rotates a bucket in memory, that store instance will not archive it on
  a later write (already deleted in memory); a fresh store reloading the file
  still archives it at its first persisting prune. Double-archiving is
  impossible because the first persisting prune deletes the bucket.
- Archive failure is non-fatal: the append error is logged (`slog.Warn`) and
  pruning/`Record` proceed — history is best-effort, quota enforcement is not
  gated on it. The cumulative `"0"` bucket never archives, and
  `normalizeCounterLocked` seeding/migration stays archive-free.

Tests: injected-clock tests in `internal/engine` — rotation via `Record`
writes exactly one history line with the prior bucket's totals/alerts, repeat
records in the new bucket do not duplicate, read-only rotation (`Counter`)
writes no archive, archive-open failure (history path is a directory) is
tolerated with `Record` still succeeding, cumulative mode writes no history
file, and a stray `"0"` bucket is pruned without an archive line.

## Candidate 7 — compaction tombstone default-on: assessed, skipped

Audit #7 proposes flipping `CompactionTombstoneEnabled`
(`internal/engine/context_compaction.go`) from opt-in
(`REFLECT_COMPACTION_TOMBSTONE=1|true|yes|on`) to default-on (unset/empty =
enabled). The audit itself flags this as needing intent: it is a
behaviour/default change, not purely additive — split-turn/truncate
compaction paths would start writing verbatim segment files by default and
event facts grow `segment_ids` where they previously omitted them. Per the
batch instructions ("SKIP candidate 7 unless purely additive"), it is **not**
implemented here; reported for a product/intent call.

> **Superseded by improve3-batch-c:** user intent was subsequently given and
> explicitly approved; `CompactionTombstoneEnabled` has been flipped to
> default-on (opt-out: `REFLECT_COMPACTION_TOMBSTONE=0|false|no|off`).
> See `docs/plans/top20-improve3-batch-c.md`. The assessment above stands
> as the pre-flip record.

## Out of scope

- Folding cross-agent bytes into the 32 KiB instruction cap (prompt-behaviour
  change; this batch is inspector + single-source refactor only).
- Block-wrapped statement families in pure-Go CodeMatch (`if`/`for`/switch/
  select/case) — honest compile-time errors stand.
- Pure-Go CodeMatch for python/typescript/tsx (L, out of scope per audit).
- Candidate 7 tombstone default flip (above).
- Quota per-axis/sliding windows, git-toplevel quota keys (design items).

## Superseded pointer

> improve3 batch A (`docs/plans/top20-improve3-batch-a.md`) supersedes the
> block-wrapped-family notes above ("Block-wrapped statement families
> ... stay unsupported" in Item 1, and the Out-of-scope bullet): pure-Go
> CodeMatch now supports `if_statement`, `for_statement` / `for_clause` /
> `range_clause`, `expression_switch_statement` / `expression_case` /
> `type_case` / `default_case`, `type_switch_statement`,
> `select_statement` / `communication_case` / `send_statement` /
> `receive_statement`, and `inc`/`dec`/`break`/`continue`/`fallthrough`
> statements, at both-builds parity under the bundled tree-sitter-go
> grammar's names. The rest of this document stands as written.
