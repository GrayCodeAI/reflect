# Top20 improve8 batch A: daemon MCP stdio leak + shared LSPManager / Refactor wiring

Base: `main` @ ce300c72. Branch: `feat/improve8-batch-a`.
Source: `/tmp/opencode/top20-audit9.md` candidates 1 and 2.

Both items are the same root-cause class: per-request construction in the
daemon (`internal/daemon/daemon.go` fresh session per request →
`cmd/options.go` fresh registry per session → `cmd/chat_tools.go` async MCP
load + `cmd/harness_tool_plugins.go` tool `start:` closures) allocates
process-backed resources (MCP child processes + reader goroutines, LSP
manager reaper goroutines/tickers + language-server processes) that no
owner ever closes. The fixes move sharing to the resource layer so
per-session registries stay independent while the underlying connections
are shared process-wide.

## Item 1 — MCP server reuse-on-register (stdio + remote)

### Evidence (re-verified at base)

- `internal/tool/mcp_tool.go:330-334`: `registerMCPServer` is a bare map
  overwrite; the superseded server is neither closed nor retained.
  `mcp.Server.Close` (`internal/mcp/mcp.go:352`) has no production caller
  outside connect/ListTools error paths.
- Every daemon request re-runs the async loader
  (`cmd/chat_tools.go:378-385`) → `LoadMCPToolsWithOptions`
  (`mcp_tool.go:243`) → `mcp.ConnectWithOptions` spawns a child process
  (`mcp.go:118,128`) and a `readLoop` goroutine (`mcp.go:149`). One leak
  per request per configured server.

### Identity and close semantics (chosen)

Registry entries keep the public name key (the resource tools in
`mcp_resources.go` look servers up by name) plus an identity key:

- stdio: `name | command | args | env` (env canonicalized by sorted
  `k=v` pairs; env changes the child's behavior, so it is part of
  identity). Timeout and include/exclude are *not* identity: they are
  per-tool wrapper state applied fresh on every load
  (`applyMCPToolOptions`/`filterMCPTools`), so a reused connection still
  honors the new load's timeout/filter/approval-category.
- remote: `name | type | url | headers` (headers canonicalized the same
  way; different credentials are a different server).

Reuse rules, all decided under `connectedMCPServers` lock but with the
actual `Close` calls made *after* unlocking (stdio `Close` can wait up
to 5s for child exit; the lock must never be held across a handshake or
a close):

1. **Same identity, live existing server → keep existing, close the new
   duplicate, bind tools to existing.** A pre-connect fast path makes
   the common daemon case spawn nothing at all: if a live entry with the
   same identity exists, `ListTools` runs on it and no child is spawned.
   Two concurrent first loads can both miss the fast path and spawn;
   the loser is closed at register time (connect-then-dedupe), so the
   handshake never holds the lock and exactly one child survives.
   Closing the *old* server here was rejected: in-flight sessions hold
   tools bound to it, and an unchanged config gives no reason to churn.
2. **Different identity under the same name → close old + replace
   (newest wins).** This preserves the previous overwrite semantics
   (the resource registry is keyed by name, so two servers cannot both
   be the named server) minus the leak. Keeping the old server would
   silently bind the new session to the wrong command/URL. Documented
   tradeoff: tools from an in-flight session bound to the superseded
   server fail after the replace; a same-name redefinition is a config
   change, and alternating configs (two workspaces, same server name,
   different command) thrash connect/close per request instead of
   leaking — correct, if not free.
3. **Same identity but dead existing server → replace.** Liveness is an
   optional `Alive() bool` interface check (`*mcp.Server.dead`,
   `*mcp.WSServer.closed`); servers without it are assumed live. A dead
   entry is closed (idempotent) and superseded by the fresh connection.
4. **ListTools failure on the winner** closes and evicts the winner
   (mirrors the previous close-on-list-error behavior, but now also
   evicts the map entry so a later load reconnects instead of reusing a
   closed server).

Failure-isolation note: sharing means one server's death affects all
sessions bound to it. `mcp.Server` is already mutex/pending-map guarded
for concurrent `Call`s and `Close` races are handled by `sync.Once`;
the next load after a death reconnects via rule 3.

### Implementation shape

- `connectedMCPServers.servers` becomes `map[string]mcpServerEntry`
  where an entry is `{key string, client mcpClient, listTools func(ctx)}`.
  The `listTools` closure captures the concrete transport's `ListTools`
  signature (stdio has no ctx) so both loaders list tools on the
  *winner* uniformly.
- `registerMCPServer(name, key, client, listTools)` returns
  `(winner, supersededToClose)`; callers close the loser outside the
  lock, then list tools on the winner and bind to it.
- `getMCPServer`/`listMCPServers` keep their signatures (unwrap entry
  clients) so `mcp_resources.go` is untouched.
- `(*mcp.Server).Alive()` and `(*mcp.WSServer).Alive()` added.
- The stale comment at `cmd/chat_tools.go:263` ("defaultRegistry is
  shared…") is corrected: registries are per-session; MCP connections
  and LSP managers underneath are now shared.

### Tests (item 1)

Helper-process harness in `internal/tool` (stdio MCP server re-execing
the test binary, appending its PID to a pidfile on startup):

- Sequential double-load, same identity: exactly one spawned PID, both
  tool sets bound to the identical server pointer, one live child
  (pid liveness probe via `kill(pid, 0)`).
- Concurrent double-load race: both succeed, same winner pointer for
  both tool sets, exactly one live child.
- Close-on-replace: load same name with a different env identity;
  the first PID is dead on return, the second load binds a new server,
  exactly one live child.
- Unit tests of `registerMCPServer`/`lookupMCPServer` with tracking
  fakes: same-key keeps first (new closed), different-key replaces
  (old closed), dead-existing replaced.
- Remote twin: `httptest` JSON-RPC server counting `initialize` calls;
  two `LoadRemoteMCPToolsWithOptions` calls → one `initialize`, tools
  bound to the same server pointer.

Cleanup closes/kills every registered test server so no helper process
outlives the test binary.

## Item 2 — One shared per-cwd LSPManager + wire RefactorTool.Manager

### Evidence (re-verified at base)

- `lsp.NewManager` spawns a reaper goroutine (`manager.go:64`) stopped
  only by `Close` (`manager.go:251`), which has zero production callers.
  Every registry activation constructs ≥2 managers
  (`cmd/harness_tool_plugins.go:67` LSPTool, `:165` MCPLSP), so the
  daemon leaks ≥2 reapers per request.
- A third factory exists in the format hook
  (`internal/tool/lsp_format_hook.go:29-44`), with its own `sync.Map`
  (and a race that constructs a discarded manager — hence a discarded
  reaper — when two goroutines miss simultaneously).
- `RefactorTool.Manager` (`internal/tool/refactor.go:777`) is never set
  in production (`NewRefactorTool` + harness `start:` verbatim), so
  `rename_symbol` always takes the regex fallback.

### Design

- `lsp.SharedManagerFromProject(dir)` in `internal/lsp`: process-wide
  cache keyed by normalized dir (lexically cleaned absolute path; `""`
  stays `""`). Construction happens under the cache mutex only on a
  miss, so there is exactly one manager (and one reaper) per distinct
  dir, ever — no discarded losers. `NewManagerFromProject` is unchanged
  as the explicitly-unshared constructor (tests that close their own
  managers keep using it).
- All four consumers use the shared cache:
  - `cmd/harness_tool_plugins.go` LSPTool `start:` →
    `lsp.SharedManagerFromProject(cwd)`
  - MCPLSP `start:` → same
  - RefactorTool `start:` → now sets
    `tool.NewRefactorTool()` + `Manager: lsp.SharedManagerFromProject(cwd)`,
    so `rename_symbol` resolves through the language server (existing
    `renameSymbol` logic: real LSP rename when a server is configured
    for the file, regex fallback retained when the manager errors, has
    no config, or no server handles the extension).
  - Format hook (`lspManagerForDir`) delegates to
    `lsp.SharedManagerFromProject(dir)`, deleting its private
    `sync.Map`; the hook keeps its existing rule of keying by the
    edited file's directory, so a file at the workspace root shares the
    registry's manager and nested dirs get their own (bounded by the
    set of dirs actually edited).
- **Cache bound / eviction: none, by design.** One entry per distinct
  cwd/dir for process life (daemon workspace roots are few; format-hook
  dirs are bounded by dirs edited). Closing an evicted manager would
  break still-live registries holding it, and dropping the map entry
  without closing would not bound goroutines anyway because tool
  structs retain the pointer — so eviction buys nothing until there is
  a refcounted manager lifecycle, which is out of scope. Documented
  consequence: LSP config is loaded once per cwd per process; a
  settings change needs a restart (the tradeoff the format hook
  already made).
- Safety: `LSPManager` is already a mutex-guarded pool with refcounted,
  deduplicated client initialization (`manager.go:111-183`), designed
  for concurrent acquirers.

### Tests (item 2)

- `internal/lsp`: same dir (including `"."`/trailing-slash spellings)
  returns the identical pointer; different dir returns a different
  pointer; goroutine count does not grow across repeated same-dir
  calls after the first (one reaper per dir).
- `cmd`: two `registryForWorkspace` builds for one cwd yield LSP,
  MCPLSP and Refactor tools whose `Manager` fields are the identical
  pointer, non-nil for Refactor (the previously unwired field); a
  different cwd yields a different manager.
- `internal/tool`: `RefactorTool` with the fake-LSP harness
  (`fakeEncodingManager`) renames via the language-server path —
  output carries "via language-server rename", no "regex fallback",
  file content matches the LSP rename.

## Verification

- `go build ./...`
- `go test ./internal/mcp/ ./internal/lsp/ ./internal/tool/ ./internal/daemon/ -run 'MCP|LSP|Refactor'`
  (plus the new shared-manager/registry tests which match those names)
- `gofmt` on touched files.
