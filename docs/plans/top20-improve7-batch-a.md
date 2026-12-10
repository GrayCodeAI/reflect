# Top20 improve7 batch A: line-mode ask-user timeout + MCPLSP delegation

Base: `main` @ a9523df4. Branch: `feat/improve7-batch-a`.
Source: `/tmp/opencode/top20-audit8.md` candidates 1 and 2.

## Item 1 — Line-mode ask-user gets the 5-minute bound

### Evidence (re-verified at base)

- Line/print host: `configureInteractivePrompts` (`cmd/prompt_input.go:130-132`)
  still wires ask-user to a bare `input.readLine(...)` — the last unbounded
  interactive prompt. Its permission sibling in the same closure is already
  bounded via `readLineCtx` + `context.WithTimeout(..., interactivePromptTimeout)`
  (`prompt_input.go:126-128`, improve6-batch-b).
- TUI precedents: `cmd/chat.go:376-385` wires `SetAskUserFn` with a hard
  5-minute select returning `("", fmt.Errorf("question timed out"))`;
  `cmd/chat_update_prompts.go:621-626` resolves `""` after
  `interactivePromptTimeout` (tick `cmd/chat_model.go:590`).
- The improve6-B deferral premise ("ask-user has no ctx in its signature",
  `prompt_input.go:150-154`) is answered by those precedents: the timeout
  return shape is `("", "question timed out")`, and the line host can parent
  its own `context.Background()` timeout because no caller ctx exists.

### Routing and fail-safe contract

- New seam `askUserLine(input, question)` mirroring `answerPermissionPrompt`:
  builds `context.WithTimeout(context.Background(), interactivePromptTimeout)`
  and delegates to `askUserLineCtx(input, question, ctx)` (ctx-injectable so
  tests use a short deadline over a fake `promptInput`, exactly like the
  permission tests in `cmd/prompt_input_timeout_test.go`).
- `askUserLineCtx` reads via the existing `readLineCtx`. Deadline expiry maps
  to `("", errAskUserTimedOut)` where the error text is `"question timed out"`
  (TUI `cmd/chat.go:383` parity). Other read errors (IO, no interactive
  input) propagate unchanged.
- Callers verified fail-closed on error (empty answer + error never hangs and
  never approves):
  - Session dep propagates the error (`internal/engine/session.go:340-344`).
  - `AskUserQuestionTool` returns it as the tool error
    (`internal/tool/ask_user.go:67-69`).
  - Skill-distillation approver denies on any error
    (`cmd/skill_distillation.go:103-106`).
  - Hierarchy import approver denies on any error
    (`internal/tool/hierarchy.go:212-215`).
  - Subagents deny deterministically (`internal/engine/agent_session_tool.go:252-254`).
- In-time answers are byte-identical: same prompt format
  (`"\n%s\n> "`), same `TrimSpace` behavior from `readLineCtx`.
- `confirmDestructive` (`cmd/ui.go`) stays untimed by design (user-invoked
  CLI confirmation; improve6-B rationale stands).
- Stdin-branch abandonment is inherited verbatim from `readLineCtx`
  (`prompt_input.go:67-77`): tty branch closes the tty and frees the reader
  goroutine; stdin branch leaves one goroutine blocked in
  `ReadString(os.Stdin)` for the process lifetime (never close stdin) —
  accepted tradeoff, identical to permission/consent. The stale
  `answerPermissionPrompt` comment ("ask-user deliberately keeps the
  unbounded readLine") is updated.

### Tests (item 1)

Fake-`promptInput` pipe pattern from `prompt_input_timeout_test.go`:
tty-branch timeout returns `"question timed out"` + empty at the deadline and
invokes `unblock`; stdin-branch timeout still returns at the deadline;
in-time answer unchanged; nil-reader error unchanged; production wiring via
`configureInteractivePrompts` resolves in-time answers through the same seam.
Every call runs under a watchdog so a regression to unbounded blocking fails
fast.

## Item 2 — MCPLSP delegates to the real LSPTool backend

### Evidence (re-verified at base)

- `MCPLanguageServerTool.Execute` (`internal/tool/mcp_lsp.go:58-183`) never
  executes anything: every action (definition/references/rename/diagnostics/
  hover/symbols) returned advice text (`"Use CodeGraph search …"`, `` `go vet` ``
  suggestions, …) with a nil error, despite a description promising real
  lookup/rename (`mcp_lsp.go:29-31`).
- Registered ungated, no `start:` wiring (`cmd/harness_tool_plugins.go:161`),
  unlike the P0-3 honesty pattern in the same list (`:83-95`,
  GenerateMedia/ComputerUse/CodeMatch hidden while backend unavailable,
  direct Execute fails closed).
- Real backend exists in-package: `LSPTool{Manager}`
  (`internal/tool/lsp.go:20-22`), wired via `start:` at
  `harness_tool_plugins.go:67-69` with **no `available:` gate** — it is
  ungated/always-available: with a manager it queries the language server,
  without one it falls back to codegraph (`definition`/`references`) and the
  local linter subprocess (`diagnostics`, `lspDiagnostics`), and `rename`
  fails closed with a named prerequisite. Therefore MCPLSP delegating to it
  may also stay ungated (no `available:` gate added): once it really
  executes, there is no honesty gap to hide. It gains only the same
  `start:` closure as LSPTool so catalog activation supplies a manager.
- `internal/lsp/client.go` has no Hover method (verified: Diagnostics,
  GotoDefinition, FindReferences, DocumentSymbol, PrepareRename, Rename
  only) — hover has no local backend.

### Delegation mapping table

`MCPLanguageServerTool` gains `Manager *lsp.LSPManager`, kept with value
receivers so the bare `MCPLanguageServerTool{}` catalog value still satisfies
`tool.Tool` (schema-provider tests construct it bare). `LSPTool.Execute` is
split into decode + `run(ctx, LSPInput)`; MCPLSP decodes its own (unchanged)
wire schema, maps fields, and calls `run` on `LSPTool{Manager: t.Manager}`.
Tool name `MCPLSP`, aliases, and input schema (including the `hover` enum
value and `newName` spelling) are preserved for host compatibility.

| MCPLSP action | LSPTool action | Path | Line/Column | Symbol | NewName | Backend behavior |
|---|---|---|---|---|---|---|
| `definition` | `definition` | `file → path` | forwarded | forwarded | — | Language server if configured for the file, else codegraph search (symbol, or symbol extracted from `line`) |
| `references` | `references` | `file → path` | forwarded | forwarded | — | Language server if configured, else codegraph callers |
| `rename` | `rename` | `file → path` | forwarded | `symbol` (old name; auto-locates when line/column absent) | `newName → new_name` | Language-server workspace edit applied through the guarded transactional pipeline (real rename, not the old stub's preview-only advice); honest error when no manager/server/names |
| `diagnostics` | `diagnostics` | `file → path` | — | — | — | Language server if configured, else local linter subprocess by extension (`go vet`, `tsc`, `py_compile`, `cargo check`). The MCPLSP-only `language` field is retained in the schema but ignored — the backend keys off the file extension/server config |
| `symbols` | `symbols` (internal) | `file → path` | — | — | — | `DocumentSymbol` via the language-server path (`executeLanguageServer` already implements it). When no server handles the file, `run` now returns an explicit "symbols requires a configured language server" error instead of falling through to `unknown LSP action` (LSPTool's public schema still does not advertise `symbols`) |
| `hover` | — (none) | — | — | — | — | Honest typed error naming the gap: the local LSP client implements no `textDocument/hover` request. Never advice-text-as-result |

Unknown actions keep the existing `unknown action: %s` error. Old stub
parameter-guard strings (`"Provide 'file' …"`, nil error) are deleted;
missing/invalid inputs now surface the backend's own errors or its
codegraph fallback messages, which is the honest-execution behavior.

Risk noted (audit8): the catalog `start:` closure creates a second
`LSPManager` for MCPLSP, which can spawn duplicate language-server processes
for the same file. Mitigated by lazy start (manager only spawns on first
use) and the idle reaper in `internal/lsp/manager.go`; accepted per audit
scope ("mirroring LSPTool's").

### Tests (item 2)

`internal/tool/mcp_lsp_test.go` (new) reuses the fake-LSP-server harness
(`fakeEncodingManager`, `internal/tool/lsp_encoding_test.go`; extended with
`definition`/`references`/`documentSymbol` handlers returning the fixture's
`alpha` locations/symbols) and asserts per action:

- `definition`/`references`/`diagnostics`/`symbols` return the fake server's
  data (diagnostic message, symbol name, file locations), not advice text —
  no `"Use CodeGraph"`, no `` `go vet` `` suggestion strings.
- `rename` delegates and actually rewrites the fixture file
  (`alpha → beta`), proving execution rather than a preview.
- `hover` returns an error naming the missing hover backend and no result.
- Bare `MCPLanguageServerTool{}` (nil manager) rename fails closed with the
  backend's prerequisite error instead of advice; unknown action errors.
- Schema/name/aliases unchanged.

## Verification

- `go build ./...`
- `go test ./internal/tool/ ./cmd/ -run 'AskUser|MCPLSP|LSP|Prompt'`
- `gofmt` on touched files.

## Out of scope

- Implementing `textDocument/hover` in `internal/lsp` (LSP-server client
  feature; hover stays an honest error until then).
- Sharing one `LSPManager` between LSPTool and MCPLSP registrations
  (registration lifecycle change; audit8 accepted the second manager).
- Deleting the MCPLSP tool/alias (delegation keeps the alias surface;
  maintainer alternative in audit8 was delete outright).
- `confirmDestructive` timeout; any change to the 5-minute
  `interactivePromptTimeout` value.
