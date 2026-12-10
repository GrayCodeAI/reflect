# Top20 improve6 batch B: line-mode permission prompt timeout

Base: `main` @ 343e8051. Branch: `feat/improve6-batch-b`.
Source: `/tmp/opencode/top20-audit7.md` candidate 2 (line-mode prompts:
engine 5-minute timeout unreachable).

## Evidence (current code at base)

- Engine: `promptDecisionWithSummary`
  (`internal/engine/safety/permission_engine.go:941-988`) calls
  `pe.PromptFn(...)` **synchronously** at `:960` and only afterwards
  selects on the response channel vs `ctx.Done()` (`:983-984`) vs
  `time.After(5 * time.Minute)` (`:985-986`). The 5-minute deny is
  unreachable if `PromptFn` never returns.
- Line/print prompter: `configureInteractivePrompts`
  (`cmd/prompt_input.go:112-154`) installs a `PermissionFn` that blocks
  in bare `input.readLine(...)` (`:114`; `readLine` at `:55-65` is a
  blocking `ReadString`). It is wired in print mode
  (`cmd/chat_print.go:62,426`) as well as in-session, so an unattended
  terminal in print/line mode hangs forever instead of denying at
  5 minutes. The TUI prompter returns immediately, which is why the
  engine select fires there.
- The ctx-aware reader already exists from improve5-batch-d
  (`promptInput.readLineCtx`, `cmd/prompt_input.go:78-110`, used by the
  extension-consent line prompt at `cmd/extension_consent.go:58,86`
  with `interactivePromptTimeout`, `cmd/chat_model.go:210`, 5 min).
  It runs the blocking read in a goroutine feeding a buffered (cap 1)
  channel and returns `ctx.Err()` on expiry.
- `safety.PermissionRequest.Context` (`permission.go:25`) is set by the
  engine to the call's ctx at `permission_engine.go:961`, so the line
  prompter can parent its timeout on the turn ctx: caller
  cancellation/deadline still wins, and the 5-minute cap applies when
  the parent is unbounded.

## Routing point and timeout semantics

- Scope is strictly the line-mode **permission** prompt in
  `configureInteractivePrompts` (`cmd/prompt_input.go`). The closure
  now builds
  `context.WithTimeout(req.Context /* or Background when nil */,
  interactivePromptTimeout)` and passes it to a new
  `answerPermissionPrompt(sess, input, req, ctx)` helper (the consent
  path's `promptConsentLine` seam, mirrored so tests can inject a
  short ctx over a fake `promptInput`).
- The helper reads via the existing `readLineCtx` — no new reader
  machinery. On any read error (deadline exceeded, cancellation, IO
  error, no interactive input) it takes the **existing** error branch
  unchanged: print `(denied: err)` to stderr and
  `resolvePermissionResponse(&req, false)`.
- Fail-closed verification (engine side): `PromptFn` has no error
  return (`func(PermissionRequest)`, `permission_engine.go:73`); its
  only error signal to the engine is the `Response` channel. Sending
  `false` — exactly what the error branch does — reaches the select at
  `:971-981` and yields `DecisionDeny` / `ReasonUserPrompt` /
  "Permission denied by user.", and the pending-approval hook records
  the request as rejected (`:972-978`). A timeout is therefore
  indistinguishable from an explicit user "n" downstream: deny, never
  allow. The engine's own 5-minute `time.After` remains as a backstop
  for prompters that return without responding; in line mode the
  prompter's own deadline now fires first (same 5-minute family,
  `interactivePromptTimeout`).
- In-time answers are unchanged: prompt text, lower-casing, and the
  `y`/`yes` allow and `s`/`session`, `d`/`deny-session`,
  `p`/`allow-project`, `x`/`deny-project` remember branches are moved
  verbatim into the helper; anything else (including empty) denies.
- Behavior change (parity with TUI): a human who takes longer than
  5 minutes at one print-mode prompt now gets a deny instead of an
  unbounded wait. This matches the TUI permission card and the
  pending-approval TTL (`PendingApprovalTTL = 5 * time.Minute`).

## Deliberate exclusions

- `confirmDestructive` (`cmd/ui.go:28-39`) stays untimed by design: it
  is a user-invoked CLI confirmation for a destructive, hard-to-undo
  action the user themselves initiated in the foreground — not a
  mid-turn prompt racing a turn deadline. Timing it out would silently
  reclassify "user walked away from a deliberate destructive-action
  confirmation" into the same deny an explicit "n" produces, and there
  is no engine ctx or 5-minute parity target for it (improve5-batch-d
  rationale stands for this path). It also fails closed already when
  non-interactive (`CanPrompt()` gate).
- Ask-user (`sess.SetAskUserFn`, `prompt_input.go:130-132`) is out of
  this item's strict scope: its signature carries no ctx and no engine
  timeout select sits behind it, so it needs its own design (what an
  ask-user timeout should return) rather than a mechanical reuse.
  Left on `readLine` unchanged.

## stdin-branch abandonment (documented tradeoff, reused as-is)

`readLineCtx`'s contract (`prompt_input.go:67-77`) applies verbatim:
on the `/dev/tty` branch `unblock` closes the tty, the blocked read
fails, and the reader goroutine exits through the buffered channel.
On the stdin-terminal branch `unblock` is nil (stdin is never closed),
so on timeout the goroutine stays blocked in `ReadString(os.Stdin)`
for the process lifetime — one leaked goroutine, and input typed
later could be consumed by the abandoned reader rather than a
subsequent prompt. This is the same documented risk the consent path
accepted; timeout still denies fail-closed, so the leak never gates
progress. No new machinery is invented here. One sharpening vs
consent: consent opens a fresh `promptInput` per prompt, while print
mode opens one session-shared input (`chat_print.go:60,424`). On the
tty branch the timeout therefore closes the session's tty, and any
later prompt in that run reads a closed file and denies immediately
on the read-error branch (fail-closed, no hang; the deferred session
close's second `Close` is already ignored). On the stdin branch the
abandoned goroutine stays blocked on the shared reader itself, so a
later prompt's read competes with it for typed input — the accepted
residual risk of reusing `readLineCtx` as-is.

## Tests

- `cmd/prompt_input_timeout_test.go`:
  - tty-branch fake (never-yielding `io.Pipe` reader + `unblock`
    closing it, mirroring `extension_consent_timeout_test.go`):
    short-deadline ctx denies (response `false`) well within a
    watchdog bound and invokes `unblock`.
  - stdin-branch fake (`unblock` nil): timeout still denies; reader
    goroutine abandonment is the documented behavior (pipe closed in
    cleanup to release it).
  - In-time answers through the helper (`y`, `yes`, `Y`, `n`, empty)
    resolve exactly as before.
  - Read-error fail-closed: nil-reader input denies (existing
    `errNoInteractivePromptInput` branch).
  - Every helper call runs under a watchdog so a regression to
    unbounded blocking fails fast.
  - Existing `configureInteractivePrompts` tests (`s`/`y`/`p`/`d`
    against a nil-`Context` request) keep passing, pinning the nil-ctx
    normalization.
- `internal/engine/safety/`: pin that a `PromptFn` responding `false`
  (the line prompter's error/timeout branch) yields `DecisionDeny` /
  `ReasonUserPrompt` for an ordinary prompting tool call — the
  fail-closed contract this item relies on.

## Verification

- `go build ./...`
- `go test ./cmd/ ./internal/engine/safety/ -run 'Prompt|Timeout|Permission'`
- `gofmt` on touched files.

## Out of scope

- Ask-user line-prompt timeout (no ctx in its signature; own design).
- `confirmDestructive` timeout (deliberate, above).
- Any change to the 5-minute `interactivePromptTimeout` value or the
  engine's `time.After(5 * time.Minute)` select.
- Closing stdin or otherwise unblocking the stdin branch.
