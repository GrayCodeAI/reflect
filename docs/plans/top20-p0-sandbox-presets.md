# P0-4: Sandbox presets and doc reconciliation

Status: Implemented (verified: `go build ./...` and
`go test ./internal/sandbox/... ./internal/tool/... ./internal/config/... ./cmd/...`
green on the implementing commit)
Source: Codex sandbox presets, dsh fail-closed sandbox behavior, Grok
sandbox profiles — concepts only; no upstream code copied. Report:
`reports/Top harness features for Reflect.md` (P0-4, lines 255-267);
audit: `research_notes/.../reflect_audit.md` §3/§10.

## Existing reflect capabilities (verified at 8525e51a)

- Backends: `off`/`docker`/`microsandbox`/`bwrap`/`seatbelt`/`os`
  (`internal/sandbox/sandbox.go`), default `off` (host execution).
- Reachable via `REFLECT_SANDBOX` env, settings `sandbox`, and the harness
  profile `shell.sandbox` (`cmd/harness_shell.go`); `shell.e2b` remote
  shell exists separately (`internal/sandbox/e2b`), and the Linux-only SSH
  workspace helper (`internal/sshworkspace`) is a separate fail-closed
  sandbox consumed only via `tools.ssh`.
- Gaps found: no preset concept (no read-only mode anywhere); the seatbelt
  profile was `(allow default)(deny network*)` with no filesystem
  restriction; `NormalizeMode` mapped bogus backend names to `off`, so a
  typo in env/settings/profile silently selected host execution; the
  settings comment still said "off | docker"; `codex-adoption-plan.md`
  claimed sandboxing had been removed, which is false for current main.

## Decision

Adopt-host (G06). Opt-in named presets orthogonal to the backend; default
stays `off`/host. Concepts only (the preset names `read-only`,
`workspace-write`, `full` are the familiar user-facing terms); no
third-party code. `CGO_ENABLED=0` unaffected; no Relay code.

### Preset mapping

`full` = the backend's historical default, unchanged. Tighter presets are
enforced only where the backend can express them; otherwise the run fails
closed with `SANDBOX_UNAVAILABLE` — never a weaker silent fallback.

| Preset | docker | bwrap (linux) | seatbelt (darwin) | microsandbox |
|---|---|---|---|---|
| `read-only` | workspace `:ro`, `--network none` | `--ro-bind` workspace, `--unshare-net`, ephemeral tmpfs `/tmp` | `(deny network*)(deny file-write*)` (except `/dev/null`) | unavailable (see below) |
| `workspace-write` | workspace rw, protected entries re-mounted `:ro`, `--network none` | workspace rw bind, protected entries `--ro-bind` after it, `--unshare-net`, tmpfs `/tmp` before the workspace bind | deny writes except under workspace; deny writes to protected entries inside it | unavailable (see below) |
| `full` | historical: rw bind, network unrestricted | historical: rw bind, `--unshare-net` kept | historical: `(allow default)(deny network*)` | historical argv |

Notes and deliberate limitations:

- `read-only` constrains the host workspace. A docker container's own
  ephemeral layer (e.g. `/tmp` inside the container) remains writable and
  is discarded with `--rm`; bwrap gets an ephemeral tmpfs `/tmp` for the
  same reason. Seatbelt has no ephemeral layer, so its read-only profile
  denies all writes (except `/dev/null`) and workspace-write allows no
  `/tmp` scratch — commands needing scratch outside the workspace are
  refused and can use the escalation path below.
- microsandbox: the known `msb` CLI exposes no read-only mount or network
  toggle that reflect controls, so `read-only`/`workspace-write` on that
  backend return `SANDBOX_UNAVAILABLE` instead of running weaker than
  requested. `full` is unchanged.
- E2B (`shell.e2b`) is untouched: it is a per-call remote sandbox with no
  host workspace mounted, so host-workspace presets do not apply.
- Protected paths kept read-only inside writable roots (where the backend
  supports it): `.git`, `.ssh`, `.gnupg` (mirroring
  `internal/sshworkspace` `protectedEntry`) plus `.aws` (credential dir
  already treated as sensitive by `internal/pathsafe`). Docker/bwrap
  overlays are emitted only for entries that exist in the workspace
  (docker would otherwise create empty host dirs; bwrap would fail);
  seatbelt deny rules are emitted for all four names.

### Wiring

- Settings (`internal/config/settings.go`): fixed the stale
  "off | docker" comment; new `sandbox_preset` field alongside `sandbox`.
  Both accept `mode`, `preset`, or `mode:preset` (either order). Values are
  validated with the strict parser when set via `/config`
  (`SetGlobalSetting`), and merged by `MergeSettings`.
  Repo-local project settings (`projectSafeSettings`) strip both fields,
  so a checked-in `.reflect/settings.json` cannot weaken the user's
  sandbox posture (e.g. back to host). The stale comment fix is at the
  `Sandbox` field.
- Env: `REFLECT_SANDBOX`, `REFLECT_SANDBOX_PRESET`, `REFLECT_SANDBOX_IMAGE`.
  Historical precedence is preserved: env first, settings fields override
  per-field when set, then the profile-injected sandbox is the fallback
  when neither enabled a sandbox.
- Profile: `shell.sandbox` config gains `"preset"` (e.g.
  `{"mode":"docker","preset":"workspace-write"}`; a preset-only config
  selects the `os` backend). Shape is validated at profile load; binary /
  platform availability is enforced at execution time.
- Host PTY tools stay disabled whenever any sandbox setting is non-off,
  including preset-only selections (`LocalPTYAllowedForSetting`).

### Fail-closed behavior

`internal/sandbox` exports `ErrSandboxUnavailable` (message/code
`SANDBOX_UNAVAILABLE`). Unknown mode/preset, `off`+preset contradictions,
unsupported platforms (including `os` on Windows, bwrap off Linux, seatbelt
off macOS), and missing backend binaries (or an unreachable docker daemon)
all produce it, and the command is not executed. The previous silent
degradation — `NormalizeMode(bogus)` → `off` → host execution in
`bash.go` — is removed from all production call sites: resolution now goes
through `ParseSandboxSetting`/`ResolveConfig` in the Bash tool, profile
validation, and settings. `NormalizeMode` remains as a documented legacy
lossy helper with no production callers.

### One-step-wider escalation

Presets order `read-only` → `workspace-write` → `full`. When a sandboxed
command fails with a sandbox-denial signature (permission denied,
read-only file system, operation not permitted, network unreachable, …),
`sandbox.RunWithEscalation` offers exactly one retry, one step wider on the
same backend, gated by an `Approver` callback: called at most once, retry
at most once, no chain to `full`. Declined/absent/erroring approvers return
a typed `*sandbox.EscalationRequiredError` (code
`SANDBOX_ESCALATION_REQUIRED`) carrying the offer — widening never happens
silently. `SANDBOX_UNAVAILABLE` is not a denial and never escalates.

In the Bash tool the approver rides the existing session permission check
(`ToolContext.PermissionCheck`, i.e. the engine's `EvaluateTool` seam), so
widening inherits whatever approval behavior the permission layer
currently provides. Dependency: a parallel workstream
(`feat/permission-collapse`) is changing permission tiers; this change
deliberately depends only on the `PermissionCheck` signature, not on tier
numbers or prompt mechanics, and does not merge that branch. If the
collapse changes what that seam prompts for, escalation behavior follows
it without sandbox changes.

### Doc reconciliation

`docs/plans/codex-adoption-plan.md` gained a correction note at the top
pointing here; its historical "sandbox removed" rows are left intact as
history, explicitly marked superseded/stale for the sandbox items.

## Verification

- Preset × backend matrix unit tests (`docker`/`bwrap` args, seatbelt
  profile strings) in `internal/sandbox/sandbox_presets_test.go`.
- Fail-closed tests: bogus backend/preset parsing and `Run`, missing
  binaries (empty PATH), platform matrix via injected GOOS/lookPath.
- Escalation tests: approval granted once (both steps), declined/nil/error
  approver never retries, no second escalation after a failed retry,
  non-denial failures and `full` produce no offer.
- Live bwrap integration (skip-if-binary-absent / unusable kernel):
  workspace-write writes succeed, protected `.git` writes are refused
  read-only, read-only refuses workspace writes.
- Bash-tool tests: bogus env fails closed without touching the host;
  resolution precedence; approver rides `PermissionCheck` exactly once.
- Settings tests: set/validate `sandbox` + `sandbox_preset`, bogus values
  rejected, merge behavior, project-settings stripping.
- `go build ./...`, `go test ./internal/sandbox/...` plus touched
  packages (`internal/tool`, `internal/config`, `cmd`), gofmt clean.
