# Top20 improve batch A: LSP UTF-16 offsets + `/context` hierarchy honesty

Base: `main` @ a48f1d9d. Branch: `feat/improve-batch-a`.
Source: `/tmp/opencode/top20-audit3.md` candidates 1 and 2.

## Item 1 — LSP character offsets are UTF-16, not runes

Evidence (audit #1):

- `internal/lsp/format.go` treated `Position.Character` as a rune index
  (`[]rune(line)[:pos.Character]`). For astral-plane characters (emoji,
  CJK Ext-B, musical symbols) UTF-16 (2 units) != runes (1), so
  format-on-edit edits were rejected out-of-range or mis-spliced mid-line.
- `internal/lsp/client.go` sent no `general.positionEncodings` in
  `initialize` and discarded the result, so per the LSP spec servers
  default to UTF-16 — the encoding the old code did not implement.
- Correct precedent: `internal/tool/lsp.go` `utf16ColumnToByteOffset`
  (rename path) already walks UTF-16 units, counting runes `>= 0x10000`
  as 2.

Approach:

- New `internal/lsp/encoding.go` is the single home for position-encoding
  conversion:
  - `PositionEncoding` (`utf-16` / `utf-8` / `utf-32`) with normalization
    (empty/unknown => spec default `utf-16`).
  - `OfferedPositionEncodings()` = `["utf-16"]` only. Rationale: the
    existing tooling (rename apply path, `findSymbolPosition` column
    production) is UTF-16-correct; offering only UTF-16 keeps every
    consumer correct on that path, and servers that ignore the
    capability still default to UTF-16 per spec — safe on the wire in
    both cases. Offering UTF-8 first would have required re-threading
    encoding through position *production* (definition/rename requests),
    not just edit application.
  - `NegotiatePositionEncoding(serverDeclared)` / parsing of the
    `initialize` result (`capabilities.positionEncoding`): a declared
    encoding is honored only if it was offered; anything else (absent,
    empty, unknown, or a non-offered value from a non-conformant server)
    falls back to `utf-16`.
  - `ColumnToByteOffset(line, column, enc)` converts a 0-based LSP column
    to a byte offset for any of the three encodings. UTF-16: astral runes
    count 2 (exact reuse of the rename-path walk; a column landing
    between surrogate halves snaps forward to the next rune boundary,
    preserving prior rename behavior — servers must not emit such
    columns). UTF-8: column is a byte offset and must land on a rune
    boundary. UTF-32: column is a rune index. Out-of-range columns error
    instead of mis-splicing.
  - `UTF16Length(s)` for column production.
- `internal/tool/lsp.go`: `utf16ColumnToByteOffset` and `utf16Length`
  become one-line delegations to `internal/lsp` (same signatures and
  error substrings), so format and rename share one conversion.
- `internal/lsp/client.go`: sends
  `capabilities.general.positionEncodings: ["utf-16"]`, captures the
  `initialize` result, stores the negotiated encoding on the client
  (default UTF-16 before/without negotiation), exposes
  `(*LSPClient).PositionEncoding()`. Initialize-params construction is
  extracted to a helper so the offered encodings are unit-testable
  without spawning a server.
- `internal/lsp/format.go`: `ApplyTextEdits` keeps its signature and now
  means UTF-16 (the negotiated/spec-default encoding);
  `ApplyTextEditsWithEncoding(content, edits, enc)` is the
  encoding-aware core. `FormatFile` applies edits with the client's
  negotiated encoding. BMP behavior is byte-identical to before
  (rune == UTF-16 code unit there).

Tests: astral UTF-16/UTF-8/UTF-32 column conversion (incl. mid-surrogate
snap, mid-rune UTF-8 rejection, out-of-range), format edits over
astral text (whole-line range exceeding rune count, mid-line replace
after emoji), negotiation parsing (absent/null/utf-16/non-offered/
garbage initialize results), and the initialize params offering
exactly `["utf-16"]`.

## Item 2 — `/context` inspector must list hierarchy files

Evidence (audit #2):

- `cmd/chat_subcommand_context.go` showed only
  `LoadInstructionFilesFrom(dir)`, which knows nothing of
  `.reflect/rules/*` or `paths:` scoping.
- The real startup prompt (`internal/config/config.go`
  `BuildDeferredContextWithDirs`) does the opposite of what the
  inspector claimed: it excludes paths-scoped instruction files
  (`excludePathScopedInstructions`, delivered on demand via
  `HierarchyForPath`) and appends unscoped `.reflect/rules/*.md`
  (`GlobalRules`).

Approach (single source of truth, display-only — prompt assembly
output is unchanged):

- New `LoadInstructionInventory(cwd)` in `internal/config` builds the
  inventory from the exact calls the prompt path makes:
  - `Startup`: `excludePathScopedInstructions(LoadInstructionFilesFrom(cwd))`
  - `Deferred`: the scoped files that call excludes, with their
    `paths:` globs (new `LoadedInstruction.Paths`, also populated by
    `prepareHierarchyFile` for hierarchy-loaded files).
  - `PrimaryPath` / `PrimaryScoped`: via the existing
    `primaryAgentsMDPath` / `PrimaryAgentsMDPathScoped`.
  - `GlobalRules`: the same `GlobalRules(cwd, HierarchyOptions{})`
    result appended at startup (unscoped `.reflect/rules/*.md`).
  - `HierarchyRules`: every `.reflect/rules/*.md` summary (path, bytes,
    patterns, scoped flag) from the same `loadRuleFiles` loader
    `GlobalRules` filters.
- `BuildDeferredContextWithDirs` now consumes `LoadInstructionInventory`
  for its startup-instructions and global-rules parts, so prompt and
  inspector cannot drift apart again.
- `FormatInstructionInventory` renders: startup-loaded instruction
  files (as actually injected), hierarchy rule files (unscoped =
  startup-loaded; scoped = on-demand with `paths:` globs), and
  deferred/scoped instruction files (scoped primary marked
  `scoped primary, deferred/on-demand (paths: ...)`).
  `FormatInstructionInspector` (existing API/output) is preserved.
- `cmd/chat_subcommand_context.go` becomes a thin wrapper over
  `LoadInstructionInventory` + `FormatInstructionInventory`.

Tests: fixture-repo snapshot tests in `internal/config` (scoped primary
marked deferred and absent from startup prompt, unscoped rule at
startup, scoped rule listed on-demand with globs, unscoped primary
case with no deferred section) cross-checked against
`BuildDeferredContextWithDirs`; `/context` command tests in `cmd`
covering the same claims through the slash command. Existing
`TestContextSubcommand_ShowsInstructionInspector` expectations
(`Loaded instruction files (1):`) are preserved.

## Verification

- `go build ./...`
- `go test ./internal/lsp/... ./internal/tool/ ./cmd/ -run 'Context|LSP|Format'`
  plus full `./internal/lsp/...` and context command tests.
- `gofmt -l` clean on changed files.

Non-goals: offering UTF-8 negotiation (would require threading
encoding through position production in the LSP tool); changing any
prompt-assembly output; changing hierarchy delivery semantics.
