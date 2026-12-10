# P1-1: Classifier Auto-Approve (Env-Gated)

Status: Implemented (2026-12-10) — targeted tests pass (`internal/engine/safety`, `internal/engine`, `internal/config`, `internal/permissions`, `internal/daemon`, `cmd`); `go build ./...` clean.
Source: report `reports/Top harness features for Reflect.md` (P1-1, G02); audit `research_notes/Top harness features for Reflect/reflect_audit.md` §2. Competitor auto-mode prompts (Claude/Codex/Qwen) are unpublished — this defines Reflect's own policy.
Decision: Adopt-host policy, Relay-owned model call (G02). Concepts only.

## Existing (verified on current main APIs)

- Deterministic Bash classifier: `internal/permissions/advanced.go` `Classifier.Classify` (safe/unsafe/unknown, segment-wise).
- Deterministic edit classifier: `isSafeFileWrite` in `internal/engine/safety/permission.go` (inside project, not sensitive/`.env`/key-cert, not under `.git`).
- Permission waterfall: `internal/engine/safety/permission_engine.go` `evaluateToolDecision` — DryRun → Governance → NeverAllow → PreToolUse hooks → spec gate → destructive hard-deny (`tool.IsDestructiveCommand`) → exact rules → remembered rules → untrusted/unknown prompt → deterministic profile allow → bypass → prompt.
- Relay facade: `internal/provider/gateway.Gateway.Generate(ctx, relayengine.GenerateRequest)` is the only Relay boundary (`internal/provider/gateway/gateway.go`); sessions reach it via the reflect-owned `ChatClient` (`internal/engine/client_interface.go`). No classifier-shaped facade call exists, so P1-1 defines a Reflect seam and the host wires the existing ChatClient behind it. No provider/protocol code is added to Reflect.
- Unattended signals today: `reflect exec` and the daemon install deny-all `PromptFn`s (`cmd/exec.go`, `internal/daemon/daemon.go`); there is no CI-context helper.
- Audit seams: in-memory permission audit ring (`permissionAuditLog`, `/autonomy audit`) and `metrics.PermissionMetrics`, both recorded by `decorateDecision` on execution checks only.

## Dependency / merge note

Sequenced after P0-1 (permission collapse, `feat/permission-collapse`) and P1-2 (approval-as-data, `feat/approval-data`) in the report. Built against current main APIs to minimize merge surface: the decision waterfall gains exactly one stage (classifier) plus a deferred-dangerous flag; scalar classifier policy rides the existing `PolicySnapshot`/`clone()` machinery alongside `NeverAllow`; new reasons live in `classifier_auto.go`, not the shared const block. If P0-1 collapses tiers, the classifier stage stays after deterministic/profile allows and before the prompt. If P1-2 persists pending approvals, classifier decisions can be journaled through the same audit entry shape (`ClassifierAuditEntry` already carries tool, args hash, verdict, model id, latency, reason).

## Seam design (where the host wires Relay)

- `safety.AutoClassifier` (`internal/engine/safety/classifier_auto.go`): `Classify(ctx, ClassifierRequest) (ClassifierResponse, error)`. Request carries tool, bounded summary, identity, args hash, deterministic label. Response carries verdict + Relay-returned model id. Nil seam = disabled.
- Host adapter `relayAutoClassifier` (`internal/engine/classifier_auto_wire.go`): calls the session's existing `ChatClient.Chat` (production: Relay gateway facade) with a zero-temperature single-word prompt. Payload sent to the model is only `{tool, summary, deterministic}` — never full raw args or identity. Response parsed by `safety.ParseClassifierVerdict` (strict: JSON `{"verdict":…}` or first token approve/allow/deny/block families; anything else unknown → deny). Model id taken from the response route.
- Wiring point: `cmd/options.go` `configureSessionStartup` constructs `engine.NewSessionAutoClassifier(sess)` and calls `PermSvc().ConfigureClassifierAuto(...)` only when `settings.classifier_auto` **and** `REFLECT_CLASSIFIER_AUTO=1`. The session adapter resolves client/provider/model per call, so transport reattachment stays effective. Daemon sessions inherit wiring via `daemonSessionFactory → newConfiguredReflectSessionFactory → configureSessionStartup`.
- Unattended marking: `reflect exec` (main + fan-out) and the daemon chat handler call `SetClassifierUnattended(true)` next to their deny-all prompt installs. Subagents propagate the seam in `agent_session_tool.go` and are marked unattended (their prompt is deny-all).

## Policy table

Runs only when enabled, only on execution checks (never `EvaluateTool` previews), only for calls the deterministic classifiers/profile/bypass did not already allow, and never for untrusted/unknown tools (those prompt earlier, unchanged).

| Case | Outcome |
|------|---------|
| Tool already allowed by deterministic classifier/profile or bypass | Unchanged (classifier never consulted) |
| Classifier approves | Allow (`classifier_approved`) |
| Classifier denies | Deny (`classifier_denied`), counts toward loop guard |
| Seam error / timeout (10s default, `ClassifierTimeout`) / unparseable verdict | Deny (`classifier_unavailable`), counts toward loop guard |
| Seam unavailable (nil) interactive | Falls through to user prompt |
| Seam unavailable unattended (flag, context marker, nil PromptFn, or CI env) | Deny (`classifier_unavailable`) |
| Dangerous pattern, no `classifier_auto_allow_dangerous` match | Deny without consulting classifier (`classifier_dangerous_blocked`; destructive-list commands keep the pre-existing hard-deny outcome) |
| Dangerous pattern + allowlist match | Consult classifier; approve allows, anything else denies. Remembered/exact allows and bypass cannot shortcut this; deny rules still win |
| Loop guard: 3 consecutive denials (`ClassifierLoopGuardLimit`) | Stops consulting classifier for the session; interactive surfaces to prompt (`classifier_loop_guard` audited), unattended denies. Reset via `ResetClassifierLoopGuard`/new session; an approve resets the consecutive count |

Dangerous = existing `toolsafety` destructive list (rm -rf, git reset --hard, force-push, drop table, dd, mkfs, find -delete/…) plus Reflect supplementary patterns: force-push variants (`git push -f/--force-with-lease`), recursive rm without `-f`, `terraform/pulumi apply`, `kubectl apply/replace`, prod-deploy phrasings, `vercel --prod`, `wrangler/fly deploy`.

Audit: every classifier-stage outcome appends `ClassifierAuditEntry{time, tool, args_hash=SHA256(tool+NUL+argsJSON), verdict, model_id, latency, reason}` to a 256-entry ring shared across clones (`PermissionEngine.ClassifierAuditRecent`, `PermissionService.ClassifierAuditRecent`); the existing permission audit ring/metrics also record the final decision via `decorateDecision`.

Settings: `classifier_auto` (bool, default false) and `classifier_auto_allow_dangerous` (rule specs, Tool(pattern) form) in `internal/config/settings.go`; both stripped from project settings (`projectSafeSettings`) so a repo cannot enable the mode or its dangerous allows. `/config` keys `classifier_auto` / `classifier_auto_allow_dangerous` supported.

## Deviations / decisions

- Seam named `AutoClassifier`, not `Classifier`: `permissions.Classifier` is the existing deterministic type/field.
- Env gate is conjunctive (setting **and** `REFLECT_CLASSIFIER_AUTO=1`) at the host composition root; the env var alone or the setting alone does nothing. Unit tests set engine fields directly to exercise policy below the wiring gate.
- Interactive seam-unavailable degrades to the human prompt instead of denying (a human is present; absence of a wire-up must not brick interactive sessions). Unattended seam-unavailable denies.
- Classifier explicit deny is a hard deny (not a prompt fallback); only loop-guard trips and seam absence surface to the user interactively.
- Dangerous deferral is the single narrow exception to the H6 destructive hard-deny, and only when classifier auto is enabled, an allowlist spec matches, and the classifier approves. With the mode disabled (default) the hard-deny is byte-for-byte the previous behavior.
- Preview evaluation (`EvaluateTool`) never consults the classifier, so UI previews show `ask` and no model cost/audit side effects occur.
- Model id in audit is the Relay route model when present, else the client-configured model.

## Verification

- `go build ./...` clean; `gofmt` clean on touched files; race run on classifier tests clean.
- `go test ./internal/engine/safety/ ./internal/config/ ./internal/engine/ ./internal/permissions/ ./internal/daemon/ ./cmd/` all pass.
- Fake-seam tests cover approve/deny/error/timeout/garbage, dangerous with/without allowlist (+ remembered-allow cannot shortcut), unattended approve/unavailable/context-marker, loop-guard trip/reset/consecutive-reset, audit hash+model+latency, snapshot propagation, env gate, dangerous-pattern table, Relay adapter payload hygiene (no identity/hash leak) and garbage handling, settings merge/project-strip, and disabled-mode zero-change regression (deterministic table spot-checks + seam never consulted + zero classifier audit entries).
- Not default-on. Promotion to default-on is a P2 decision requiring decision data (report Risks/Deferred).
