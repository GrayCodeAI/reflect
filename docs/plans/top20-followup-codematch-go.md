# Top20 follow-up — pure-Go CodeMatch for CGO_ENABLED=0 builds

Branch: `feat/codematch-go` (base `main` @ `ead63a6d`). Concepts only — no
competitor code copied. The cgo tree-sitter path (`code_match_cgo.go`) is
untouched.

## Problem (evidence from the tree)

- Release builds use `CGO_ENABLED=0`. Before this change,
  `internal/tool/code_match_nocgo.go` always returned
  `backend not configured: CodeMatch requires a cgo build ...`, and
  `CodeMatchAvailable()` returned `false`.
- That `false` also gated the tool out of the default catalog
  (`cmd/harness_tool_plugins.go`: `{tool: tool.CodeMatchTool{}, available:
  tool.CodeMatchAvailable}`) and made `reflect doctor` report CodeMatch
  unwired. The deferred item was already named in
  `docs/plans/top20-p2-extras.md` ("pure-Go CodeMatch replacement" deferred).
- Result: the shipped binary advertised a structural-search tool in docs
  that could never run in the shipped configuration.

## Decision

Implement a pure-Go engine for the `!cgo` build over the standard library's
`go/parser` + `go/ast`, answering the **same CodeMatch query shape and
output contract** as the cgo engine for Go files, and return an honest
requires-cgo error for everything else. `CodeMatchAvailable()` is now
`true` in both builds, so Go structural search is admitted to the default
catalog in release builds.

A regex/textual fallback for non-Go files was considered and **rejected**:
it would silently downgrade a structural tool to text matching while
keeping the structural name and captures, which is exactly the dishonesty
the backend-status work (P0-3) removed. `Grep`/`CodeSearch` already exist
for textual search; non-Go CodeMatch users get a clear error pointing at
them (and at cgo builds) instead.

## Evidence rationale: what AST adds over Grep + LSP

| Approach | What it knows | Where it fails for this job |
| --- | --- | --- |
| `Grep` (text/regex) | Bytes on lines | False positives in comments and string literals (`// func fake...`, `"Handler()"`); cannot distinguish a *definition* from a *call* from a *mention* of the same name; method declarations (`func (s *Server) Start()`) and selector calls (`pkg.Do()`) need fragile regex heuristics; formatting/multiline signatures break patterns |
| LSP (e.g. gopls) | Resolved symbols, references, types — needs a server process, project configuration, initialisation/indexing, and the binary present | Heavyweight and often unavailable (server not installed, workspace not initialised, offline/sandboxed run); answers "where is this symbol defined/used", not "find every AST node shaped like X capturing its parts" in one declarative pass over arbitrary files |
| `go/ast` (this change) | The syntax tree, per file, no server, no build, no index | Syntax only: no type checking or cross-package name resolution (see Limitations) |

Concretely, the AST adds, over Grep:

1. **Syntax-awareness** — comments are not parsed as declarations and
   string literals are `*ast.BasicLit`, not call expressions, so neither
   can false-positive (covered by `TestCodeMatchCommentsDoNotFalsePositive`
   and the string-literal case in `TestCodeMatchPureGoCallPattern`).
2. **Positional disambiguation** — the same identifier text is a function
   name (`*ast.FuncDecl.Name`), a type name (`*ast.TypeSpec.Name`), a callee
   (`*ast.CallExpr.Fun`), or a selector field (`*ast.SelectorExpr.Sel`)
   depending on where it sits in the tree. One pattern language selects
   exactly one of those shapes.
3. **Whole-node captures with spans** — `@fn` captures the entire
   declaration (with line span + snippet) while `@name` captures the
   identifier inside it, in a single match. Grep would need two passes
   plus manual span reconstruction.
4. **Formatting independence** — signatures split across lines, or with
   comments between tokens, parse to the same tree.

Versus LSP, go/ast trades resolution for availability: it runs anywhere
the binary runs (`CGO_ENABLED=0`, no server, no project load), file by
file. It **complements** LSP (which remains the tool for
resolved go-to-definition/references); it does not replace it.

### Limitations (stated plainly)

- No type information: a selector call `pkg.Do()` is matched syntactically;
  the checker never confirms `pkg` is a package or `Do` a function.
  Shadowed/local names with the same spelling match the same shape.
- `identifier` / `type_identifier` / `field_identifier` are all
  `*ast.Ident` in go/ast; their distinction is enforced by tree position
  (which field resolved them), not by a separate node kind.
- Files with Go syntax errors are skipped (the cgo/tree-sitter engine is
  error-tolerant; `go/parser` reports the file and we move on — the file
  still counts in `files_scanned`, mirroring the cgo loop).
- Grouped declarations: `(type_declaration) @t` matches the whole
  `type (...)` block; use `(type_spec ...) @spec` for per-type hits.

## Query coverage (pure-Go dialect)

Same S-expression shape as the cgo examples; compiled and validated
**before** any file is walked (`code_match_go_query.go`), so malformed or
unsupported patterns fail fast with the offending construct named.

Supported node types: `function_declaration`, `method_declaration`,
`type_declaration`, `type_spec`, `call_expression`, `selector_expression`,
`struct_type`, `interface_type`, `field_declaration`,
`field_declaration_list`, `parameter_declaration`, `parameter_list`,
`identifier`, `type_identifier`, `field_identifier`, `string_literal`.

Supported fields: `name` / `receiver` / `parameters` / `result` on
function/method declarations; `name` / `type` on `type_spec` (and
`name` as tolerant shorthand on `type_declaration`); `function` on
`call_expression`; `operand` / `field` on `selector_expression`;
`name` / `type` on field/parameter declarations.

Verified examples (each is exercised by a test):

```text
(function_declaration name: (identifier) @name) @fn
(method_declaration name: (identifier) @name) @method
(type_declaration (type_spec name: (type_identifier) @name) @spec) @decl
(call_expression function: (identifier) @callee) @call
(call_expression function: (selector_expression field: (field_identifier) @sel) @callee) @call
(struct_type (field_declaration name: (field_identifier) @name) @field) @struct
(function_declaration) @f
```

Unfielded nesting uses direct syntactic children where go/ast has them
(`type_declaration > type_spec`, struct `field_declaration`s) and a
descendant search otherwise — a documented, deliberate widening relative
to tree-sitter's direct-child rule, because go/ast's tree is flatter.

**Unsupported** (compile-time error, never a silent empty result):
python/typescript/tsx (see below); unknown Go node types (e.g.
`import_declaration`, `assignment_statement` — use a cgo build for the
full grammar); unsupported fields; alternation `[...]`, quantifiers
`? * +`, anchors, `#eq?`-style predicates, and quoted anonymous tokens;
`func` literals are not `function_declaration`s (tree-sitter agrees).

## Non-Go behaviour (honest error)

- `language=python|typescript|tsx` →
  `language "python": CodeMatch requires a cgo build for
  python/typescript/tsx tree-sitter grammars (... CGO_ENABLED=0 ... Go
  structural search via go/ast is available but other languages are not)`.
- `language` unset + a python/typescript-shaped pattern
  (`function_definition`, `class_definition`, `arrow_function`, …) →
  the same requires-cgo error, not zero matches.
- `language=go` + a non-Go node type → `invalid pattern for go: node type
  %q is not a Go node ...`.
- `language` unset + a Go pattern over a mixed tree scans `.go` files
  only (other extensions are skipped and uncounted, as unconfigured
  grammars are in the cgo walk).

## Output contract (mirrors the cgo engine)

Identical payload (`pattern`, `files_scanned`, `matches`, `truncated`,
`hits[]` with `file`/`start_line`/`end_line`/`captures`/`snippet`), same
walk skip-dirs (`.git`, `node_modules`, `vendor`, `.reflect`,
`__pycache__`, `dist`, `target`), same result ordering (file, then start
line), same 12-line snippet cap with `... (truncated)`, same `limit`
semantics (default 30, max 200), capture names deduplicated in
capture-position order, and matches with no `@capture` skipped. Like the
cgo build, `captures` carries capture **names**; the matched text is in
`snippet`.

Availability surfaces updated to match: tool `Description()`/schema,
`CodeMatchBackendStatus()` (`internal/tool/backend_status.go`),
`reflect doctor` (`cmd/backend_status.go`), and the README tool row now
say Go-only-via-go/ast in pure-Go builds instead of "unavailable".

## Tests

New: `internal/tool/code_match_nocgo_test.go` (`!cgo` only) — availability +
backend status, identifier/selector call patterns (incl. string-literal
non-match), type/method/struct-field patterns, malformed/unknown-node/
unsupported-field/quantifier errors, non-Go honest errors (explicit
languages and auto-detect), auto-detect Go-only scanning. Existing Go
tests in `code_match_test.go` now **run** (not skip) in both builds via the
`codeMatchAvailable`/`codeMatchFullAvailable` gates; the python test
skips only in pure-Go builds.

Verification commands:

```bash
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go test ./internal/tool/ -run CodeMatch -count=1
go test ./internal/tool/ -run CodeMatch -count=1   # cgo path, unchanged
CGO_ENABLED=0 go test ./cmd/ -run 'TestDoctorBackendStatus|TestUnwiredToolsHidden' -count=1
gofmt -l internal/tool cmd   # expect no output for touched files
```

## Non-goals

No type checking or name resolution; no pure-Go tree-sitter for
python/typescript/tsx; no regex fallback masquerading as structural
search; no change to the cgo engine, its grammars, or its behaviour.
