# Top20 improve8 batch B — shared securitylog handles + real LSP hover

Base: `main` @ ce300c72. Source audit: `/tmp/opencode/top20-audit9.md`
candidates 3 (engine securitylog handles opened per Session/store, never
closed) and 4 (LSP hover is the last honest-error action). Branch
`feat/improve8-batch-b`.

## Item 1 — Shared process-wide securitylog handle (single-entry cache)

### Evidence (re-verified at base)

- `securityLog.record` lazily opens a fresh `securitylog.Log` (new fd at
  `internal/securitylog/securitylog.go:113`) per Session on first event
  (`internal/engine/security_events.go:34`). Dir is `""`→`DefaultDir()`
  normally, `<trial>/security` for eval sessions (`session.go:382`).
- Every `FilePendingApprovalStore` lazily opens its own chain log at two
  sites (`pending_approval_store.go:155` `bindChainLocked`, `:238`
  `RejectAll`); a store is created per session (`session.go:291`) and per
  eval trial (`session.go:384-385`).
- `Log.Close` (`securitylog.go:377-388`) has production callers only for
  the daemon's own log — never for either engine site. The daemon mints
  a session per request, so each request that records a denial /
  classifier / usage event or binds an approval chain leaks an fd.
- Thread-safety verified (not assumed): `Append` (`securitylog.go:215`)
  takes `Log.mu` (`:66`), then the inter-process flock (`:221`), then
  reloads and re-validates the whole chain (`loadChain`, `:227`) before
  writing — explicitly so multiple handles/processes are correct.
  `Close` takes the same `Log.mu` (`:378`). One shared handle is therefore
  safe for concurrent appends; the handle also self-heals seq/hash if
  another process appended in between.

### Decision: one-entry process-wide cache keyed by resolved dir

Mirror improve7-B's shared file-audit handle (`tool_service.go:551+`),
in a new `internal/engine/shared_securitylog.go`:

- Cache state: `sharedSecLogMu`, `sharedSecLogDir` (resolved dir),
  `sharedSecLog *securitylog.Log` — at most **one** entry.
  `sharedSecurityLogLocked(dir)` (cache mu held): resolved-dir hit →
  return cached handle; miss → `securitylog.New(resolved)` first, and
  only on success swap it in and `Close` the previous handle. Opening
  before closing means a failed open for the new dir keeps the previous
  handle usable and is retried on the next append. The transient state
  during a switch holds two fds; the retained state holds one.
- Dir resolution: `""` → `securitylog.DefaultDir()` (mirrors the old
  `security_events.go` fallback); otherwise `filepath.Abs` (which also
  Cleans) so `.`/`..`/relative spellings of one dir share one key.
- **Production appends go through `appendSharedSecurityLog`**, which
  holds the cache mu across lookup + `Append`. This is load-bearing:
  close-on-switch must never race an in-flight append that fetched a
  pointer for the old dir (that append would fail with "log closed").
  Holding the cache mu across open/append serializes engine security
  appends (denial/approval-rate events, not per-tool traffic) and makes
  switch+append atomic w.r.t. other engine appends. Lock order is
  always cache mu → `Log.mu` → flock; no path inverts it.
  `sharedSecurityLog(dir)` (locking wrapper returning the pointer)
  exists for tests/inspection; its doc states the pointer may be closed
  by a later switch and must not be retained across appends.
- Call sites stop caching handles:
  - `securityLog` keeps only `dir` + warn-once flag (its own mu still
    guards `warn`); `record` calls `appendSharedSecurityLog(sl.dir, …)`
    and warns once on open-or-append failure (previously two messages;
    now one — no caller/test pins either string).
  - `FilePendingApprovalStore.chain` field is deleted;
    `bindChainLocked` appends via the helper (error still fails `Save`,
    fail-closed as before) and `RejectAll` appends best-effort via the
    helper (error still ignored, as before).
- Eval isolation: keyed by dir, and eval sessions use
  `<trial>/security` ≠ caller `DefaultDir()`, so an eval append can
  never touch the caller log — under interleaving the single-entry
  cache closes/reopens per switch and each append still lands in its
  own dir's file (Append reloads the chain, so reopening continues the
  chain with no gaps). Same stance as `classifier_audit.go:61`: several
  paths already skip eval entirely at a higher layer; this change does
  not alter which paths record, only how handles are held.
- No `Close` lifecycle exists for Session/store, so none is invented:
  the shared handle closes on dir switch or at process exit (same
  documented stance as the shared file-audit handle). Consequence:
  single-entry churn when dirs interleave (e.g. concurrent eval trials
  with distinct dirs) — one reopen per append in the worst case, never
  wrong-dir writes. An unbounded per-dir map was rejected because eval
  trial dirs are unique per trial and would accumulate one fd per trial
  in a long-lived eval process (audit9 candidate 3).
- Out of scope: the daemon's own long-lived `securitylog.New` handle
  (`internal/daemon/daemon.go:348`, closed on daemon stop) is unchanged;
  it already coexisted with engine handles and correctness relies on
  flock + per-append chain reload, not on handle exclusivity.

## Item 2 — Real LSP hover (`textDocument/hover`)

### Evidence (re-verified at base)

- `internal/lsp/client.go:382-486` has five sibling request methods
  (Diagnostics, GotoDefinition, FindReferences, DocumentSymbol,
  PrepareRename, Rename) over the generic `call` plumbing; grep `Hover`
  in `internal/lsp` = 0 hits.
- `executeLanguageServer` (`internal/tool/lsp.go:155-174`) has no
  `hover` case (defaults to `unsupported language-server action`), and
  `run()` has no `hover` fallback (would hit `unknown LSP action`).
- MCPLSP short-circuits hover to `errMCPLSPHoverUnsupported`
  (`internal/tool/mcp_lsp.go:29,104`) while its other actions delegate
  to `LSPTool.run`. MCPLSP already advertises `hover` in its schema.

### Decision

- `LSPClient.Hover(ctx, uri, line, char) (*Hover, error)` in
  `internal/lsp/client.go`, mirroring the siblings: sends
  `textDocument/hover` with `textDocument` + `position`; positions are
  0-based in the negotiated encoding (the `improve5-c` passthrough
  contract — `executeLanguageServer` already forwards the caller's
  1-based column verbatim and the client never converts locally, since
  no local splicing happens). A JSON `null`/empty result returns
  `(nil, nil)` ("server answered: no hover here"), distinct from an
  error. `hover` is also advertised in `initializeParams` capabilities
  and added to `ReadOnlyRetryTools` (read-only, like `symbols`).
- `Hover.Contents` is the hover **text**, decoded from all legal LSP
  `contents` shapes by `parseHoverContents`:
  1. MarkupContent `{kind, value}` → `value` verbatim (markdown or
     plaintext).
  2. MarkedString object `{language, value}` → fenced code block
     ```` ```<language>\n<value>\n``` ```` unless the value is already
     fenced (no double fence).
  3. MarkedString plain string → the string verbatim.
  4. `MarkedString[]` → each element decoded by the rules above and
     joined with a blank line (`\n\n`); empty elements dropped.
  A bare object with only `value` is returned verbatim. Any other JSON
  shape (number/bool/…) is an error, which the tool layer turns into
  its honest fallback rather than fake text. `Hover.Range` carries the
  optional result range through untouched.
- Tool layer (`internal/tool/lsp.go`):
  - `hover` case in `executeLanguageServer` →
    `formatHover(hover)`: nil/empty-contents hover →
    `"No hover found."`; otherwise the contents text itself (result =
    hover contents text). No columns are displayed, so no
    column-unit suffix applies (the `enc` param other formatters take
    is deliberately absent).
  - `hover` fallback in `run()` mirroring `symbols`:
    `"hover requires a configured language server for %s; no language
    server handled this file"` — hover has no codegraph/linter
    fallback, so the residual error stays honest instead of
    `unknown LSP action`.
  - `hover` added to LSPTool's public `action` enum (it is now a real,
    server-backed action; MCPLSP already advertised it). `symbols`
    stays unadvertised on LSPTool as before.
- MCPLSP: `hover` joins the delegating case list in `Execute`;
  `errMCPLSPHoverUnsupported` is deleted along with its doc references.
  With no manager/server, MCPLSP hover now surfaces the same honest
  `run()` fallback error as LSPTool hover.

## Tests

- engine (`shared_securitylog_test.go`, reset helper mirroring
  `resetSharedFileAuditForTest`):
  - single handle per dir: two `securityLog`s / repeated lookups on one
    dir return the identical `*securitylog.Log` (incl. `.`/`..`
    spelling), events from both land in the one chain;
  - dir switch reopens: lookup for dir B closes dir A's handle
    (`Append` on the retired handle errors `log closed`), switching
    back yields a fresh handle and the chain continues (seq 1,2 across
    the round trip, `Verify` intact);
  - eval never touches caller log: caller-dir and eval-dir
    (`NewEvaluationSession` wiring) records interleaved — each file
    contains only its own events; an eval pending-approval store
    chain-binds only into the trial dir;
  - concurrent interleaved appends to two dirs never fail
    `log closed` and land in the right chains (the cache-lock-held-
    across-Append design);
  - pending stores share: two stores on one `ChainDir` append
    `approval_pending` seq 1,2 into one chain through the one handle,
    `RejectAll` appends `approval_reject_all` to the same chain.
- lsp (`hover_test.go`): `parseHoverContents` table over MarkupContent
  (markdown + plaintext), MarkedString object (fence + already-fenced),
  plain string, `MarkedString[]` mixed join, empty array/string, and
  malformed shapes (error); `parseHoverResult` null/empty → nil hover,
  valid result preserves contents + range.
- tool: fake-server harness gains a `textDocument/hover` handler
  (position-validating in the fake's negotiated encoding, like rename)
  with shape selected by env (`REFLECT_FAKE_LSP_HOVER_SHAPE`):
  - markup/marked/plain/array shapes return exactly the decoded hover
    text through LSPTool **and** MCPLSP (delegation);
  - UTF-8-negotiated server: explicit UTF-8 byte column lands (proves
    negotiated-encoding passthrough, no local conversion);
  - null hover (position outside the symbol, and explicit null shape)
    → `No hover found.`, no error;
  - no-server paths (nil manager on both tools, manager with no server
    for the extension) → honest `hover requires a configured language
    server` error, empty result;
  - `TestMCPLSPHoverHonestError` is replaced by the delegation +
    no-server tests above; `errMCPLSPHoverUnsupported` no longer
    exists.

## Verification

```bash
go build ./...
go test ./internal/engine/ ./internal/lsp/ ./internal/tool/ ./internal/securitylog/ -run 'Hover|Security|Pending'
gofmt -l internal/engine internal/lsp internal/tool internal/securitylog
```
