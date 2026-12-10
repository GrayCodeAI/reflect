# Top20 improve5 batch D: CodeMatch goto/label parity, tool-AuditLog wiring, pre-TUI consent timeout

Base: `main` @ 11831857. Branch: `feat/improve5-batch-d`.
Source: `/tmp/opencode/top20-audit6.md` candidates 4 (CodeMatch goto/label),
6 (AuditLog writer), 8 (pre-TUI consent timeout). Candidates are renumbered
here as Items 1–3 in implementation order.

## Evidence (current code at base)

### Item 1 — pure-Go CodeMatch goto/label (audit6 candidate 4)

- `internal/tool/code_match_nocgo_test.go:344` (base) pins `(goto_statement)`
  as unsupported in the pure-Go dialect.
- `supportedGoQueryNodes` (`code_match_go_query.go:288-290`) has
  break/continue/fallthrough (`*ast.BranchStmt`) but no goto;
  `nodeKindMatches` (`code_match_nocgo.go:416-424`) covers
  BREAK/CONTINUE/FALLTHROUGH only; there is no `*ast.LabeledStmt` handling
  anywhere, and no `label:` field whitelisted for break/continue/goto.
- The branch label ident is reachable today only as an unfielded child of
  break/continue (`code_match_nocgo.go:1485-1490`).

Grammar field names were verified empirically against the bundled
smacker/go-tree-sitter golang grammar (the previous batches' method: dump
its parse tree and compile candidate patterns through the cgo CodeMatch
engine), because the bundled grammar ships no `node-types.json`. Findings,
which supersede the field guesses in the audit candidate:

- `goto_statement`: the label is an **unfielded** `label_name` child.
  `(goto_statement label: (label_name) @l)` fails cgo query compilation
  ("invalid unknown"); `(goto_statement (label_name) @l) @g` matches.
- `break_statement` / `continue_statement`: likewise an unfielded optional
  `label_name` child; `label:` fails compilation in cgo.
- `labeled_statement`: `label:` **is** a real field
  (`label: (label_name)`), but the following statement is an **unfielded**
  child — `statement:` fails compilation ("invalid field 'statement'").
- `label_name` is a real node type (5 hits on the probe source: two labeled
  statements, `break outer`, `goto done`, `continue done`).

So parity means mirroring the bundled grammar exactly: add the three node
types, whitelist only `label:` on `labeled_statement`, and deliberately
**not** add `label:`/`statement:` spellings the cgo grammar rejects. Both
builds then error honestly on those spellings instead of diverging.

### Item 2 — dead `/audit` surface (audit6 candidate 6)

- Reader/UI complete: `AuditLog.Record` (`internal/tool/audit.go:33`),
  `TodayEntries` (`:58`), `FormatAuditSummary` (`:81`), TUI `/audit`
  delegating at `cmd/chat_subcommand_simple.go:757-766`.
- `Record` has zero production callers; the only `AuditLog` literal is in
  `audit_test.go:17`. No constructor opens today's file, so `/audit`
  permanently prints "No file modifications recorded today."
- Existing schema (the only fields this batch records — nothing invented):
  `Timestamp, Tool, Action ("create"|"edit"|"write"|"delete"), Path,
  BackupRef?, LinesChanged?, BytesWritten?`. There is **no outcome field**,
  so denied attempts cannot be distinguished inside the schema and are not
  recorded here (see Decision).
- Guarded-write choke point `writeGuardedFile`
  (`internal/tool/path_guard.go:158`), already bracketed by
  `notifyBefore/AfterFileMutate`: Edit, MultiEdit, StructuredEdit, Patch
  (updates/creates), SmartCreate, spec tools, and the import organizer
  funnel through it. Two mutation sites bypass it while still firing the
  same P1-4 hooks: the Write tool (`file_write.go:122-126`, atomic
  temp+rename) and Patch deletes (`patch.go:206-210`, `os.Remove`). The
  pinned internal paths (`writePinnedFile`) fire no hooks and stay
  unrecorded. Recording boundary for this batch is therefore exactly the
  mutation-hook surface — the same surface hunkreview observes — so
  `/audit` neither misses Write nor invents a second, wider definition
  of "modification" (direct `os.WriteFile` callers that never fire the
  hooks, e.g. spec artifact generators, stay outside, as they also stay
  outside hunkreview).

### Item 3 — pre-TUI consent prompt has no timeout (audit6 candidate 8)

- TUI path honors ctx + `interactivePromptTimeout` (5 min,
  `cmd/chat_model.go:210`): `cmd/extension_consent.go:40-47` selects on
  `ctx.Done()` (returns `ctx.Err()`) and `time.After(...)` (deny, no error).
- Pre-TUI fallback drops ctx entirely: `return terminalConsentPrompt(req)`
  (`extension_consent.go:49`), signature takes no ctx/deadline (`:56-67`)
  and blocks forever in `readLine` (`cmd/prompt_input.go:42-52`, bare
  `ReadString('\n')`). Reachable at startup (tool-registry/hook mounts run
  before the program exists) — an unattended terminal hangs launch forever
  instead of failing closed.
- `extensionconsent.Ensure` (`internal/extensionconsent/consent.go:323-334`)
  maps both prompter outcomes to fail-closed: `(false, nil)` →
  `ErrConsentDenied`; `(false, err)` → wrapped `ErrConsentDenied`. So a
  timeout deny is indistinguishable in effect from a user deny downstream.

## Item 1 decision: goto/labeled/label_name parity

Pure-Go additions mirroring the bundled grammar:

- Nodes: `goto_statement` (`*ast.BranchStmt`, token.GOTO),
  `labeled_statement` (`*ast.LabeledStmt`), `label_name` (`*ast.Ident` in
  label position — kind check is `*ast.Ident`, position enforced by
  candidate/child resolution, exactly like identifier/type_identifier).
- Fields: `labeled_statement.label` → `LabeledStmt.Label`. No fields on
  goto/break/continue (grammar has none; supported-fields error lists
  "(none)"), no `statement:` on labeled_statement.
- Root candidates for `(label_name)`: only label idents — `LabeledStmt.Label`
  and `BranchStmt.Label` (goto/break/continue) — mirroring the existing
  positional special-cases (`type_identifier`, `field_identifier`), so a
  root `label_name` pattern does not match every ident in the file.
- Unfielded children: goto/break/continue → their `Label` ident when
  present (extends the existing break/continue case); labeled_statement →
  `[Label, Stmt]`.
- Docs: pattern examples in the `code_match_go_query.go` header comment,
  the user-facing supported-pattern strings (`code_match.go:45`
  Description, `:54` Schema), and the long unsupported-node error list
  (`code_match_go_query.go:417`) gain goto/labeled/label_name; the pinned
  nocgo test flips to honest errors for the invented spellings
  (`label:` on goto/break, `statement:` on labeled_statement).
- Tests: shared both-builds parity cases added to
  `TestCodeMatchGoControlFlowParity` (goto unfielded, labeled label-field +
  statement child, labeled+goto combined, break/continue with label_name,
  root label_name count, labeled for-loop) — patterns avoid multi-element
  list captures per the established multiplicity caveat.

## Item 2 decision: wire AuditLog through writeGuardedFile

- `OpenAuditLog() (*AuditLog, error)` in `internal/tool/audit.go`: opens
  `<StateDir>/audit/<today>.jsonl` (the exact path `TodayEntries` reads),
  `O_CREATE|O_WRONLY|O_APPEND`, file `0600` (tightened on open), dir
  `0700`. Disabled via `REFLECT_AUDIT_LOG=0|false|no|off` (the repo's
  default-on env-bool convention, cf. `REFLECT_SKILL_CURATOR` in
  `skill.go:139`): returns `(nil, nil)` — wired call sites treat nil as
  "no audit", never an error.
- Date rollover inside `Record`: the handle remembers its open date; the
  first record of a new day rotates to that day's file under the existing
  mutex (rotation failure drops that one record and retries next record —
  best-effort). Test-constructed literals (empty date) never rotate, so
  the pre-existing `audit_test.go` literal keeps its semantics.
- `ToolContext` gains `AuditLog *AuditLog` and `AuditToolName string`.
  Nil `AuditLog` = unwired = silent (unit tests, direct tool calls).
  `writeGuardedFile` is the main recording site, after a successful
  write (plus the two hook-firing bypass sites above — Write's rename
  and Patch's delete — via the same helper): `Tool` (current tool name, `"unknown"` fallback when unwired
  name), `Action` (`"create"` when the target did not exist — one cheap
  `Root.Stat` before write (Write reuses its existing `os.Stat`) — else
  `"write"`; Patch deletes record `"delete"` with 0 bytes), `Path`,
  `BytesWritten = len(data)`. `LinesChanged` is deliberately omitted: the choke point
  does not read old content (hunkreview owns diffs; reading every old
  file would tax every write). No `BackupRef`. Recording can never fail
  the tool: `Record` swallows marshal/write errors, and the audit
  constructor failure path in the engine only logs once and proceeds.
- Denied writes are **not** entered: the schema has no outcome field and
  `FormatAuditSummary` counts "file modifications today" — logging an
  attempt as a modification would corrupt that count. Denials already
  land in the tamper-evident securitylog (`recordSecurityDenial`,
  engine `security_events.go:54`). Adding an outcome field is a schema
  change left out of scope (below).
- Engine wiring: `ToolService` lazily opens the file audit log once
  (`ensureFileAuditLog()`, mutex + tried-once flag, one warning on failure —
  the `secLog()` precedent, `security_events.go:23`), distinct from the
  existing `auditLog *securitylog.Log` field (named `fileAuditLog` to
  avoid the clash). At the per-execution `ToolContext` build
  (`tool_service.go:814`) it sets `AuditLog: s.ensureFileAuditLog()` and
  `AuditToolName: tc.Name`. Engine/tool/cmd tests are hermetic
  (`testutil.InstallHermeticStorage` in each `TestMain`), so the lazy
  open lands in temp state under `go test`.
- Growth stance: append-only JSONL, one small line per guarded write,
  one file per day under `audit/`. Total growth is unbounded over years
  (∝ writes); there is no rotation/cap in this batch — the daily split
  already bounds `TodayEntries` reads to one day, old files are safe to
  delete by hand, and `REFLECT_AUDIT_LOG=off` disables recording. A cap
  would need a retention policy decision; noted in Out of scope.
- This surface is an accountability log ("what was modified, by which
  tool"), distinct from hunkreview shadow diffs (content review) and
  from the securitylog tool_exec events (tool+session, no path/bytes) —
  no duplicate reporting: only the file-modification record gains
  path/bytes here.
- Tests: OpenAuditLog creates a `0600` file under a temp state dir and
  round-trips through `TodayEntries`/`FormatAuditSummary`; env-disable
  returns nil; guarded write records create-then-write actions; denied
  path (outside allowed dirs) errors and records nothing; unwired
  context (no AuditLog) writes silently; closed-file audit log never
  fails the write; engine-level: `ensureFileAuditLog()` respects the env
  disable and the state dir, and a ToolService-executed Write through
  the wired ToolContext lands an entry readable via `TodayEntries`.

## Item 3 decision: consent line-prompt timeout

- Thread ctx: `tuiExtensionConsentPrompter`'s pre-program fallback wraps
  the caller's ctx with `context.WithTimeout(ctx,
  interactivePromptTimeout)` (5 min), mirroring the TUI branch's
  `time.After`. Nil ctx is normalized to `context.Background()` so the
  stub-shaped var can never panic on `WithTimeout`.
- `terminalConsentPrompt` becomes `func(ctx, req)` and reads via a new
  `promptInput.readLineCtx(ctx, prompt)`: the blocking `ReadString` runs
  in a goroutine feeding a buffered (cap 1) channel; the caller selects
  on result vs `ctx.Done()`. On expiry it returns `ctx.Err()`.
  `terminalConsentPrompt` maps `context.DeadlineExceeded` to `(false,
  nil)` — the exact mirror of the TUI branch's timeout deny
  (`extension_consent.go:45-46`) — and propagates other errors
  (caller cancellation, IO errors) unchanged.
- Branch handling (`prompt_input.go`): `promptInput` gains an `unblock`
  hook. On the `/dev/tty` branch (stdin piped) it closes the tty, which
  fails the blocked `ReadString` so the goroutine exits through the
  buffered channel — no leaked reader. On the stdin-terminal branch
  `unblock` is nil and stdin is **never** closed: the goroutine stays
  blocked in `ReadString(os.Stdin)` (documented abandonment risk: one
  leaked goroutine, and input typed later could be consumed by the
  abandoned reader instead of a subsequent prompt — acceptable because
  timeout denies fail startup closed and sequential prompts already
  re-open a fresh buffered reader today). Enforcement therefore applies
  on both branches; only the unblock mechanism differs. The older
  `readLine` used by the permission/ask-user interactive paths is
  untouched.
- Interactive UX unchanged when answered in time: same prompt text, same
  `parseConfirm` semantics, same fail-closed `CanPrompt()` pre-check.
- Tests: fake `promptInput` over `io.Pipe` (never written) with
  `unblock` closing the pipe — short-deadline ctx must deny `(false,
  nil)` well within a bound and trigger unblock; in-time `"y\n"` answer
  approves under a generous ctx; prompter-level: the pre-program fallback
  hands the terminal prompt a ctx carrying a ~5 min deadline; cancelled
  parent ctx propagates `context.Canceled`. Existing stub-based test
  updated to the new signature.

## Out of scope

- Pure-Go conveniences the bundled grammar rejects (`label:` on
  goto/break/continue, `statement:` on labeled_statement): rejected in
  both builds for parity. (Newer upstream grammars name a `label` field
  on goto — adopting it waits for a grammar upgrade+re-pin.)
- Audit schema `outcome` field / recording denied attempts in `/audit`;
  audit-log retention cap/rotation beyond the daily split; recording
  `LinesChanged`/`BackupRef` (hunkreview owns diffs).
- Timeout for the other line-prompt paths (`configureInteractivePrompts`
  permission/ask-user reads, `confirmDestructive`): they run inside the
  live session/TUI lifecycle, not the pre-program startup window this
  item targets.
- Any change to the 5-minute `interactivePromptTimeout` value itself.

## Verification

- `go build ./...`, `gofmt` on touched files.
- `go test ./internal/tool/ -run CodeMatch -count=1` (cgo) and
  `CGO_ENABLED=0 go test ./internal/tool/ -run CodeMatch -count=1`.
- Targeted: `go test ./internal/tool/ -run Audit -count=1` (+ `-race`
  spot run for the rollover/unblock paths),
  `go test ./internal/engine/ -run Audit -count=1`,
  `go test ./cmd/ -run ExtensionConsent -count=1`.
