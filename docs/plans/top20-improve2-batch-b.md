# Top20 improve2 batch-b — ACP extension-consent prompt

Status: Implemented (branch `feat/improve2-batch-b`, base main `0c2907c5`).
Source: `/tmp/opencode/top20-audit4.md` candidate 2 ("ACP extension-consent
prompt via `session/request_permission`"; audit3 #10, open since
`top20-p1-acp-mcp-consent.md`). Each evidence claim was re-verified against
the code before implementing.

## Evidence verified at base

- The TUI is the only host installing a default prompter:
  `extensionconsent.SetDefaultPrompter` (`internal/extensionconsent/consent.go:119`)
  is called solely from `installTUIExtensionConsentPrompter`
  (`cmd/extension_consent.go:21`). `cmd/acp.go:59` built the workspace server
  bare, so in ACP/editor sessions a changed extension capability set reached
  `Ensure` with no prompter and was silently withheld (`ErrConsentRequired`).
- Session factories load components inside `buildSession`
  (`internal/acp/server.go:430` `handleSessionNew`, via
  `cmd/options.go:408` `LoadComponents`), i.e. consent fires *during* session
  construction, before the session ID existed (minted afterwards at the old
  `server.go:435`) and before the session was registered.
- The permission machinery to reuse exists: `requestPermissionOutcome`
  (`server.go:927`), `permissionOutcome` (`server.go:894`), 5-minute
  `callContext`, and the reflect ACP client's `session/askUser`/
  `session/request_permission` handling (`internal/acp/client.go`).
- All ACP-relevant `Ensure` call sites (plugin `LoadComponents`, hooks,
  settings MCP in `cmd/chat_tools.go`) run synchronously inside the session
  factory with `context.Background()` — no session ID reaches the gate
  through `ctx`. The pending-session-ID approach (audit) is therefore the
  only channel available.

## Ordering problems found (two, not one)

1. **ID-before-build** (audit): `session/new` minted its ID after
   `buildSession`. Fix: mint the ID first and stash it as the server's
   *pending consent session* for the duration of the synchronous
   `buildSession` call; clear it on return. `handleSessionLoad` (cold path)
   already knows the ID and `handleSetWorkspace` reuses an existing ID;
   both go through the same `buildSessionForConsent` wrapper.
2. **Response routing deadlock** (found while verifying): non-prompt
   methods dispatch inline in the `Serve` read loop (`server.go:209-219`).
   A consent prompt issued during `session/new` would block that loop in
   `callContext` while the client's reply sits unread — every prompt would
   hang to timeout and deny. Fix: split `Serve` into a reader goroutine
   (scans lines, writes parse-error replies, routes responses to pending
   server-initiated requests immediately) feeding an unbuffered request
   channel consumed by the existing sequential dispatch loop. Request
   ordering is unchanged (the loop still processes requests one at a time,
   prompts still spawn handler goroutines); only *responses* bypass the
   queue, matched by JSON-RPC id. Tool-permission prompts during
   `session/prompt` already relied on this freedom.

## Bridge design (`internal/acp/consent.go`)

- `Server.extensionConsentPrompter()` adapts `extensionconsent.Prompter` to
  the existing `callContext` machinery with method
  `session/request_permission`:
  - params: spec-shaped `sessionId` + `toolCall{toolCallId,title,kind:"other",status:"pending",rawInput}`
    plus reflect-extension fields mirroring the tool-permission flow
    (`toolName:"extension-consent"`, `identity:<extension id>`, and
    `rawInput{extensionId,changed,capabilities,currentHash,storedHash}`;
    capability lines are single-lined/clipped like the TUI card, capped at
    50 shown lines).
  - options are exactly `allow`/`allow_once` and `reject`/`reject_once` —
    no `*_always`: allowance is already persisted by `Ensure`→`Approve`
    (the new hash is remembered), rejection withholds this load and leaves
    the stored hash untouched so the next session re-prompts.
  - outcome parsing accepts `allow` (and `allow_once` echoed as an id) as
    approval; everything else denies.
- **Install lifetime:** installed process-wide at `Serve` start (capturing
  the previous default) and restored on `Serve` exit — the same bounded
  pattern as the TUI's `installTUIExtensionConsentPrompter`, scoped to the
  serving lifetime instead of server construction so a constructed-but-
  never-served server cannot shadow `ModeAllowNew` policy or leak a
  prompter into non-ACP modes. Guarded additionally by a `serving` flag
  and a nil-writer check.
- **Fail-closed table** (all return deny, matching prior headless
  behaviour): no serving loop / nil writer / disconnected transport; no
  pending session (consent triggered outside a session build, e.g.
  prompt-time lazy loads — see Limitations); context already cancelled
  (returns the ctx error, which `Ensure` wraps as denied); RPC error,
  cancelled/malformed outcome, reject selection; timeout (default 5 min,
  parity with tool-permission prompts; server field override for tests).
- Non-ACP modes are untouched: no prompter is installed by exec/print/
  daemon paths, and the TUI installer/card/line prompt are unchanged
  (comment updates only).

## Limitations / accepted risks (documented, not hidden)

- The default prompter is process-global (pre-existing `extensionconsent`
  design). Safe under the server's sequential request dispatch + the
  serving guard; assumes one ACP server per process (true for the stdio
  host). Concurrent prompts for different sessions during *prompt-time*
  extension loads are already impossible to attribute without a
  ctx-carried session ID, so those loads **fail closed** (withheld)
  rather than risk prompting against the wrong session.
- The client receives `request_permission` *before* the `session/new`
  reply (the prompt happens during the build). The `sessionId` in the
  request is the ID the reply will carry (pinned by test). Editors that
  key prompts strictly by already-announced sessions will still display
  the pending prompt by id; reflect's own ACP client handles it.
- Real-editor UX is unverifiable locally; proof is wire-parity against
  fake clients (raw pipe fake asserting params, plus the existing
  `setupClientServer` harness class).

## Tests (`internal/acp/consent_test.go`, `-run 'ACP|Consent'`)

Fake ACP client over `io.Pipe` conn pairs driving real `Serve` +
`NewWorkspaceServer` with a factory that calls `extensionconsent.Ensure`
exactly like the production loaders (changed caps vs seeded approval):

- allow → `request_permission` fired with correct sessionId (equals the
  eventual `session/new` id), 2 options (`allow_once`/`reject_once` only),
  title/rawInput carry id + hashes + new capability; `Ensure` passes and
  the new hash is persisted (`StatusApproved`).
- reject → `ErrConsentDenied`, stored hash unchanged (`StatusChanged`).
- RPC error reply → deny, unchanged. Timeout (short injected timeout,
  client never replies) → deny promptly, unchanged.
- No-session guards: prompter before `Serve`, after pending clears, and
  with a cancelled ctx all deny without emitting a request.
- Cold `session/load` build prompts with the loaded session's ID.
- Pure-unit pins: params builder (changed vs new title, clipping, option
  kinds) and outcome parsing (`allow`/`allow_once` true; reject/cancelled/
  error/garbage false).
- `cmd` lifetime test: prompter installed while serving, previous default
  (nil) restored after `Serve` exits, so non-ACP modes stay fail-closed.

## Verification

- `go build ./...` — pass.
- `go test ./internal/acp/ ./internal/extensionconsent/ ./cmd/ -run 'ACP|Consent' -count=1`
  — pass (acp 0.6s; cmd includes the untouched TUI consent/card/approve
  suites plus the new prompter-lifetime test).
- Full `go test ./internal/acp/ ./internal/extensionconsent/ -count=1` —
  pass (covers the `Serve` reader refactor: conformance, client/server,
  lifecycle, cancellation).
- `go test ./internal/acp/ -race -count=1` — pass.
- `go test ./internal/daemon/ -run <ACP-touching chat tests> -count=1` —
  pass (daemon exercises `NewWorkspaceServer`+`Serve` inline).
- `gofmt -l` on touched Go files — clean; `go vet ./internal/acp/ ./cmd/` —
  clean.

## Out of scope

- TUI prompt behaviour, headless `REFLECT_EXTENSION_CONSENT` policies,
  consent approve CLI (Batch E), ACP v2, client-supplied MCP servers.
- Prompt-time (lazy) extension loads during an active prompt failing
  closed is retained behaviour; attributing them would need a
  ctx-carried session id threaded through every loader — deliberate
  follow-up only if a real prompt-time load path appears.
