# P1-9: ACP/MCP hardening + extension consent

Status: Implemented (tests pass; see Verification)
Source: report `reports/Top harness features for Reflect.md` P1-9 (G24/G25/G26);
ACP v1 protocol (agentclientprotocol.com/protocol/overview, v2 preview
announcement); Gemini CLI extension consent/env reference (behaviour only).
Audit: `research_notes/Top harness features for Reflect/reflect_audit.md` §7.

## Existing (verified at `8525e51a`)

- ACP server+client hand-rolled over stdio JSON-RPC (`internal/acp/server.go`,
  `cmd/acp.go`); `ProtocolVersion = 1` advertised but the client's requested
  version was ignored, `session/set_mode` (spec wire name) was not accepted,
  tool calls carried no ACP `kind`, failed tools reported `completed`,
  `session/load` did not replay history, and parse errors omitted `id:null`.
- MCP client stdio/http/sse/ws (`internal/tool/mcp_tool.go`,
  `internal/mcp/mcp.go`), MCP server stdio-only (`internal/mcp/server.go`).
  No per-server `includeTools`/`excludeTools`, timeout, env, or approval
  category in the settings schema.
- Plugins unsandboxed host exec (`internal/plugin/manager.go:288` area) with
  full parent-env inheritance in most subprocess paths; hooks
  (`internal/hooks`) likewise. `internal/env/scrub.go` (provider-key scrub
  for the Bash tool) and `internal/env/sanitize.go` (hijack-key filter)
  existed but extension subprocesses did not use an allowlist.
- Folder trust (`internal/trust`) already gates project hooks/plugins/MCP;
  plugin activation state (`SetInstalledEnabled`) is the existing consent
  moment for plugins.

## Decision

Adopt-host (G24+G25+G26). Pin ACP v1 with the existing hand-rolled JSON-RPC —
no generated SDK/schema vendoring (licence unverified per report Risks).
Native VS Code/JetBrains extensions: **Reject** (ACP is the editor path).
No Relay provider code.

### Dependency: permission engine

`session/request_permission` maps onto the **current main** permission
engine API (`safety.PermissionRequest` → bool callback,
`internal/engine/safety/permission_engine.go`), offered as
`allow_once`/`reject_once` only. ACP `allow_always`/`reject_always` are not
offered until the engine exposes a remembered-outcome channel; the parallel
`feat/permission-collapse` work owns tier/rule-store changes and this plan
deliberately does not touch them. MCP tools remain `Untrusted` + high-risk

> Integration update (#14 into top20-integration, after #1 permission
> collapse): `allow_always`/`reject_always` ARE now offered and wired
> trivially — selecting one records a session-scoped exact remembered rule
> (`PermissionService.RememberSessionExact` for tool+identity) in addition
> to the bool answer. Later identical calls in the same session are then
> honored by the engine's remembered-rule store without re-prompting; the
> rule still sits after governance/never-allow/destructive fail-closed
> stages and does not persist across sessions.
in the engine for every approval category (category is recorded metadata,
never auto-approval).

## ACP v1 conformance (gaps found → fixed)

| Gap | Fix |
|---|---|
| `initialize` ignored requested `protocolVersion` (v2 clients silently served v1) | Reject non-v1 with invalid-params naming the pin; absent version stays lenient for internal callers |
| `initialize` response missing `authMethods` | Present as empty array |
| Spec method `session/set_mode` (`modeId`) returned method-not-found | Accepted alongside reflect's `session/setMode`; emits `current_mode_update` |
| `tool_call`/`tool_call_update` missing `kind`; failed tools reported `completed` | `kind` mapped from tool name; status mapped from engine `ToolState` (failed/cancelled/timed_out → `failed`) |
| `session/load` never replayed history (spec requires replay before reply) | Replays user/agent/thought chunks via `session/update` before responding (cold + warm loads) |
| `session/cancel` with an id hung the caller | Acknowledges with `{}` when an id is present (notification form unchanged) |
| Parse-error response omitted `id` | `id: null` per JSON-RPC |
| Client `session/new` omitted required `mcpServers` | Sends `"mcpServers": []`; server accepts and ignores client MCP servers (reflect hosts its own tools) |

Unknown/v2 methods: method-not-found with an id, silently dropped as
notifications. No v2 shapes are interpreted.

## Extension consent

New package `internal/extensionconsent`:

- Capability set per extension (plugin: tool/hook/service/bridge commands,
  permissions, entrypoint, MCP specs incl. env **keys**; file hook:
  event/command/pattern/async/timeout; settings MCP server: type/command/
  args/url, env keys+values hashed, header names, include/exclude, timeout,
  approval category) → SHA-256 over the canonical sorted set.
- Approved hash persisted per extension ID in user state
  (`<state>/extension-consent.json`, mode 0600, hash only — never values).
  Plugin IDs bind name+directory so a same-name copy in another scope
  cannot inherit approval.
- Gate (`Ensure`): match → load. Changed/new → `Prompter` if the host
  provides one (tests exercise allow/deny); else deny fail-closed
  (`ErrConsentRequired`), including in headless/exec contexts. Policy env
  `REFLECT_EXTENSION_CONSENT=allow-new` approves declaratively;
  `=off` disables checks (escape hatch).
- Recording moments: `SetInstalledEnabled(true)` and dynamic `Activate`
  approve; `reflect trust add` approves project hook files. Loaders pass
  `BaselineNew` only where an older consent mechanism already applied
  (activation state, folder trust, user-scope placement) so pre-existing
  installs baseline once instead of breaking; any later change is gated.
  Withheld extensions contribute nothing that session (tools/components/
  hooks/MCP servers skipped with a warning; explicitly-selected package
  services return the consent error).

## Env sanitization

`internal/env.ExtensionEnv` — allowlist inheritance (`PATH`, `HOME`, `LC_*`,
`TERM`, `TMPDIR`, `SSH_AUTH_SOCK`, Windows basics) plus explicit trusted
extras, filtered by the existing hijack list (`SanitizeEnv`) and dropping
`REFLECT_*` overrides. Parent provider keys (`ScrubSet`) and `REFLECT_*`
control vars can no longer leak into: stdio MCP servers, plugin
tools/daemons/hooks/bridge/slash-commands/package-services, file hooks, or
ACP client peers. `{env:VAR}` expansion (`ExpandTrustedEnvRefs`) applies
only to trusted settings env/headers; plugin-supplied MCP servers with env
remain fail-closed skipped, and project settings cannot declare MCP
servers at all.

## MCP hardening

Settings schema (`MCPServerConfig`, snake_case + camelCase aliases):
`env`, `include_tools`, `exclude_tools`, `timeout_seconds` (0–600 validated),
`approval_category` (validated enum). Loaders take `MCPToolOptions`;
include/exclude match remote name, wire name, or legacy alias; timeout
bounds stdio server calls (`mcp.ConnectOptions`) and wraps tool execution
per server. Approval category derives from MCP annotations
(readOnly→`read-only`, destructive→`destructive`, openWorld→`network`,
else `untrusted`; config overrides) and is exposed on `MCPTool` — all
categories stay untrusted in the permission engine.

## Listeners

Verified: ACP and the reflect MCP server are stdio-only (no network
listener). The MCP OAuth callback binds `127.0.0.1:0` loopback only
(pre-existing). Remote MCP transports are outbound client connections to
user-configured URLs. No loopback+token fix was needed.

## Verification

- `go build ./...`
- `go test ./internal/env/ ./internal/extensionconsent/ ./internal/acp/ ./internal/mcp/ ./internal/config/ ./internal/hooks/ ./internal/plugin/ ./internal/tool/ ./internal/harness/commandservice/ ./cmd/ -count=1`
- New tests: ACP conformance (version gate, v1 shape, unknown-method,
  set_mode alias, cancel-with-id, parse-error id, kind/status mapping,
  permission mapping incl. cancelled→deny); consent change fixtures for
  plugin, file hook, and settings MCP server (change → withheld →
  allow-new re-approves; prompter allow/deny); env-leak unit + child
  process + plugin subprocess tests; MCP include/exclude filter,
  approval-category mapping, per-server timeout, settings schema/validation.
- `gofmt` clean on touched files.

## Follow-ups (not in this slice)

- Interactive TUI/ACP consent prompt wiring (Prompter interface is ready;
  headless deny is the wired default outside activation/trust moments).
- Dedicated `reflect extensions consent approve` CLI (recovery today:
  plugin activate, trust add, or `REFLECT_EXTENSION_CONSENT=allow-new`).
- ACP `allow_always` once the permission engine exposes remembered
  outcomes; ACP v2 migration only after v2 GA + cost check.
- Client-supplied `session/new` MCP servers remain ignored (documented).
