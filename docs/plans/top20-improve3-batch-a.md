# Top20 improve3 batch A: pure-Go CodeMatch control-flow families

Base: `main` @ fbfdad7d. Branch: `feat/improve3-batch-a`.
Source: follow-up to `/tmp/opencode/top20-audit4.md` candidate 5, implemented
in batch D (`top20-improve2-batch-d.md` Item 1) with block-wrapped statement
families explicitly left unsupported; this batch closes that gap.

## Item — Pure-Go CodeMatch: control-flow node families

Evidence (batch D):

- `if_statement`, `for_statement`, switch/select/case forms errored honestly
  in pure-Go (`CGO_ENABLED=0`) builds while identical queries worked in cgo
  builds; batch D documented them out of scope because "their tree-sitter
  shapes involve block/statement_list-family wrappers whose parity across
  grammar versions is not settled here".

Approach (validation stays compile-time and honest — unsupported
nodes/fields error before any file is walked, never a silent empty result):

- Field and node names verified against the grammar **actually linked into
  cgo builds** — the bundled `smacker/go-tree-sitter` golang grammar —
  empirically, by dumping its parse trees and probing query compile/match
  behaviour, not just the newer `tree-sitter-go@v0.25.0/src/node-types.json`
  (batch D precedent: `keyed_element` fields). Divergences found:
  - There are **no** `switch_statement`, `case_clause`, `range_statement`
    or `statement_list` nodes in the bundled grammar (all four are invalid
    node types there; v0.25 also lacks the first three). The real names are
    `expression_switch_statement` with `expression_case` / `type_case` /
    `default_case` children, and `range_clause` as a child of
    `for_statement`. Case bodies are direct statement children — no
    `statement_list` wrapper (v0.25 has one; bundled does not).
  - `for_statement` has **no** `condition`/`initializer`/`update` fields in
    the bundled grammar (query compile error): clause-form loops carry a
    `for_clause` child with fields `initializer`, `condition`, `update`
    (there are no `init`/`post` fields anywhere); bare-condition loops carry
    the condition as an unfielded child; infinite loops carry neither.
  - `select_statement` has no `body` field/block: `communication_case` /
    `default_case` are direct children (fields likewise absent on
    `expression_switch_statement`).
  - `type_switch_statement` fields `initializer`, `alias`, `value` all exist
    in the bundled grammar (`alias` only for the `t := v.(type)` /
    `t = v.(type)` guard forms; `initializer` for `switch i := 1; v.(type)`).
  - `type_case` `type:` is a repeated field (one per listed type).
- Extend the three pure-Go tables in lockstep (`supportedGoQueryNodes` /
  `supportedGoQueryFields` in `code_match_go_query.go`, matcher
  `nodeKindMatches` / `candidateNodes` / `fieldTargets` / `childCandidates`
  in `code_match_nocgo.go`), aligning names with the bundled grammar so the
  canonical spellings match identically in both builds.
- New supported nodes and fields:
  - `if_statement` — `initializer`, `condition`, `consequence`,
    `alternative` (`*ast.IfStmt`; alternative is the else block or nested if).
  - `for_statement` — `body`; plus documented pure-Go convenience
    `initializer`/`condition`/`update` flattened onto the same slots
    (grammar puts them on `for_clause`; cgo rejects them on `for_statement`
    — same accepted divergence class as batch D's `keyed_element`
    `key:`/`value:`). Matches both `*ast.ForStmt` and `*ast.RangeStmt`.
  - `for_clause` — `initializer`, `condition`, `update`; synthetic wrapper
    over a clause-form `*ast.ForStmt` (init or post present), spanning only
    the clause. Bare-condition loops never match a `for_clause` pattern in
    either build.
  - `range_clause` — `left` (expression_list over key/value), `right`
    (range expression); synthetic wrapper over `*ast.RangeStmt` spanning
    `left := range expr` without the body. `left` is absent for
    `for range xs` in both builds.
  - `expression_switch_statement` — `initializer`, `value`
    (`*ast.SwitchStmt`); `expression_case` — `value` (expression_list over
    the case list); `default_case` — no fields (also the select default).
    Case clauses are `*ast.CaseClause` distinguished from `type_case` by
    parent switch, like batch D's `var_spec`/`const_spec`.
  - `type_switch_statement` — `initializer`, `alias`, `value`
    (`value` is the asserted operand; `alias` is the guard LHS list when
    present); `type_case` — `type` (each listed type as a target).
  - `select_statement` — no fields; `communication_case` —
    `communication`; `send_statement` — `channel`, `value`;
    `receive_statement` — `left`, `right`, a synthetic wrapper over a
    receive communication (`x := <-ch` / `x = <-ch` get `left`, bare
    `<-ch` does not; `right` is the `<-` unary expression).
  - `inc_statement` / `dec_statement` (needed to capture `for_clause`
    `update:`), `break_statement`, `continue_statement`,
    `fallthrough_statement` — no fields; unfielded child is the operand /
    label when present.
- Deliberately **not** supported (honest compile-time errors, both builds'
  canonical names unaffected): `switch_statement`, `range_statement`,
  `case_clause`, `statement_list` (do not exist in the bundled grammar —
  the unsupported-node error now says so), `goto_statement`,
  `labeled_statement`, `label_name`, and invented fields (`init`, `post`,
  `guard`, `body:` on switch/select). The old batch-D test pinning
  `if_statement` as unsupported is replaced accordingly.
- Update the documented patterns in the tool `Description`/schema
  (`code_match.go`) and the dialect header comment.

Known divergences (documented, accepted):

- Pre-existing matcher semantics (batch D): a field constraint binds the
  first matching target, so capturing an element of a multi-element list
  field (`range_clause left:` over `k, v`, `expression_case value:` over
  `case 0, 1:`) yields one hit in pure-Go builds vs one hit per element in
  cgo builds. Parity patterns therefore use single-element lists or
  capture the list node itself; a pure-Go test pins the first-match count.
- `for ;cond; {}` (empty init/post clause) is indistinguishable from
  `for cond {}` in go/ast; pure-Go treats it as the bare-condition form,
  so a `for_clause` pattern misses it (cgo matches). The common spellings
  (`for cond {}`, `for i:=0;cond;i++ {}`) match identically in both builds.
- Pure-Go conveniences that cgo rejects or leaves empty: flattened
  `initializer:`/`condition:`/`update:` on `for_statement`, direct-element
  spellings under list fields (e.g. `range_clause left: (identifier)`),
  and the pre-existing descendant-fallback permissiveness for unfielded
  children. Canonical grammar spellings are the parity contract.

Tests: shared both-builds parity test `TestCodeMatchGoControlFlowParity`
(18 patterns: if/init/else-if, for clause/bare/infinite, range incl.
empty-left, expression switch + default bodies, type switch
alias/initializer/multi-type, select recv/send/default, plain send,
inc/dec coverage via clause update and dec root, fallthrough, break)
passes under both `go test ./internal/tool/ -run CodeMatch` and
`CGO_ENABLED=0 go test ./internal/tool/ -run CodeMatch`; pure-Go-only
tests pin the flattened fields, first-match multiplicity, root synthetic
candidates and the extended honest-error table (`switch_statement`,
`range_statement`, `case_clause`, `statement_list`, `goto_statement`,
invented `init:`/`post:`/`guard:`/`body:` fields). Existing CodeMatch
suites pass in both modes.

## Out of scope

- Pure-Go CodeMatch for python/typescript/tsx (L, unchanged).
- `goto_statement` / `labeled_statement` / `label_name` patterns
  (honest errors stand): labeled break/continue labels are reachable only
  as unfielded descendants in pure-Go builds, and the bundled grammar's
  label child (`label_name`) has no go/ast positional equivalent worth the
  surface here.
- Changing the matcher's first-match-wins multiplicity (batch D semantics;
  would change pinned counts in existing suites).
