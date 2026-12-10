# Follow-up: interactive TUI extension-consent prompt

Status: Implemented (tests pass; see Verification)
Source: follow-up in `docs/plans/top20-p1-acp-mcp-consent.md`
("Interactive TUI/ACP consent prompt wiring"); base `main` at `ead63a6d`.

## Problem

`internal/extensionconsent` gates every extension load (plugin packages,
file hooks, settings MCP servers) on a stored capability hash. A changed
hash failed closed everywhere outside the activation/trust moments:
interactive users got a withheld extension and a stderr warning, with no
way to renew consent in-session.

## Wiring point

- `extensionconsent.SetDefaultPrompter` / `DefaultPrompter`: a
  process-wide prompter consulted by `Store.Ensure` when `Policy.Prompter`
  is nil (mirrors the existing `credentialGate` precedent in `cmd`).
  Loaders reach the gate without a prompt channel (`plugin.Runtime`,
  `hooks.LoadHooksDir`, `cmd` MCP startup), so the host installs the
  prompter once instead of threading it through every loader signature.
- `runChat` (`cmd/chat.go`) is the only installer:
  `defer installTUIExtensionConsentPrompter(ref)()` runs before the
  registry/settings goroutines and is cleared on exit. Print/exec/repl/
  watch/ACP/daemon paths never reach `runChat`, never install a prompter,
  and keep failing closed with `ErrConsentRequired`.

`Ensure` precedence after this change: approved → new+`BaselineNew`
(silent migration baseline, never prompts) → explicit/default prompter →
`ModeAllowNew` → fail closed. Prompting therefore fires on capability
*changes* (plus genuinely new extensions whose loader passes no baseline).

## Prompt surfaces (reusing existing machinery)

- In-TUI: a `consentAskMsg` card cloned from the credential prompt —
  queueing behind permission/approval prompts (`maxPendingPrompts`),
  5-minute timeout, countdown ticks, prompt-card retirement, deny on
  quit/stream-end. `[y]` answers the prompter channel; `Ensure` then
  persists the approved hash, so the next reload skips the prompt.
  `[n]`/Esc/timeout deny (`ErrConsentDenied`) and the loader withholds
  the extension for the session. There is deliberately no autonomy-tier
  (YOLO) bypass: YOLO covers tool permissions, not silent approval of a
  changed extension capability set.
- Pre-TUI: startup loaders (tool registry MCP gate, plugin/hook mount in
  session configuration) run before the Bubble Tea program exists, so
  the prompter falls back to a terminal line prompt
  (`terminalConsentPrompt`, built on `openPromptInput`/`parseConfirm`,
  fail-closed when `!CanPrompt()`). Same body text, same persistence —
  the user answers exactly once per change either way.

## CLI

`reflect extensions consent` (new top-level command following the
`reflect trust` pattern):

- `consent` / `consent list [--json]` — recorded consent IDs, short hash,
  approval time (sorted; JSON entries are stable-ordered objects).
- `consent revoke <id> [--yes]` — removes the stored approval after
  `confirmDestructive` unless `--yes`; unknown IDs error. Next load then
  prompts (TUI) or fails closed (headless) until consent is renewed.

## Verification

- `go build ./...`, `gofmt` clean on touched files.
- `go test ./internal/extensionconsent/ ./cmd/ -run 'Consent|GoldenHelp'` —
  allow persists + reload skips prompt, deny blocks load (stored hash
  unchanged), timeout/queue, headless still denies, default-prompter and
  baseline precedence, CLI list/revoke, root-help golden updated for the
  new command.
- Broader: `go test ./internal/env/ ./internal/acp/ ./internal/mcp/
  ./internal/config/ ./internal/hooks/ ./internal/plugin/ ./internal/tool/
  ./internal/harness/commandservice/ ./cmd/ -count=1`.

## Follow-ups (not in this slice)

- ACP consent prompt via `session/request_permission` (ACP hosts stay
  fail-closed today).
- An explicit `extensions consent approve <id>` recovery command remains
  unnecessary for now: renewal happens through this prompt, plugin
  activation, `reflect trust add`, or `REFLECT_EXTENSION_CONSENT=allow-new`.
- The pre-TUI line prompt has no timeout (same as `confirmDestructive`);
  the in-TUI card expires after 5 minutes.
