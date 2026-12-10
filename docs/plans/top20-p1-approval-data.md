# P1-2: Approval-as-Data + Guardrail Scopes

Status: Implemented (2026-12-10)
Source: OpenAI/Pydantic/Vercel interrupt patterns ([approvals](https://developers.openai.com/api/docs/guides/agents/guardrails-approvals), [production](https://pydantic.dev/docs/ai/production)); report G04/G05 in `reports/Top harness features for Reflect.md` (P1-2)
Existing: in-process permission prompts with queued TUI cards (`cmd/chat_update_prompts.go`); `PermissionEngine.PromptFn` channel wait (`internal/engine/safety/permission_engine.go`); daemon steer endpoints; governance ceiling + never-allow + destructive hard-deny gates inside the engine; tamper-evident hash-chained security event log in `internal/securitylog` (the chain `reflect verify` checks, HMAC-SHA256 with its own key file).
Decision: Adopt-host (G04+G05). Concepts only; no provider/Relay code; no new HMAC secret.

## Decision

1. **Pending approvals are serializable records**, persisted before the
   user is prompted and revalidated before they are honored:
   - Schema (`safety.PendingApproval`): `{schemaVersion, toolCallID,
     toolName, argsHash, policyVersion, decisionInputs{autonomy, dryRun,
     neverAllowHash, governance}, status, createdAt, expiresAt,
     recordHash, chainSeq, chainHash}`.
   - `argsHash` = SHA-256 over canonical JSON of the exact args (sorted
     keys). `recordHash` = SHA-256 over canonical JSON of the record
     (excluding itself and the chain-binding fields).
   - **Policy version** is a fingerprint over decision inputs
     (autonomy, dry-run, governance presence, never-allow set), stable
     across restarts for the same configured policy. It deliberately
     contains no tier names-as-enums beyond the autonomy input: if a P0-1
     tier rename changes the fingerprint, stale approvals re-prompt
     instead of being honored under the wrong policy.
   - **Integrity binding reuses the existing securitylog hash chain.**
     Each save appends an `approval_pending` entry pinning
     toolCallID + recordHash + argsHash + policyVersion and stores the
     entry's seq/hash in the record. Revalidation replays
     `securitylog.Verify` and requires the record's entry verbatim. With
     chain binding disabled the record hash alone is the integrity
     signal. No new HMAC secret is introduced.
   - **Revalidation is fail-closed.** Args-hash mismatch, policy-version
     mismatch, expiry (5 min, matching the interactive prompt timeout),
     or a not-yet-approved status → fresh prompt. Record-hash or chain
     mismatch → integrity rejection (record deleted, never honored).
   - **Persistence**: one sidecar file per session
     (`<sessionID>.pending-approvals.json`) in the sessions dir, written
     atomically (safewrite), so records survive JSONL/SQLite/generation
     backends alike. Approved records are consumed when execution of
     that tool call is attempted (no replay); denied/short-circuited
     calls keep their record for resume.
   - **Resume surface**: `PermissionService.ResumePendingApproval(
     toolCallID, args)` for hosts replaying an interrupted call, plus
     the inline pre-prompt hook in `promptDecisionWithSummary` (a valid
     approved record skips the prompt; anything else re-prompts).
2. **Guardrails are named host middleware with input/tool/output
   scopes** (`internal/guardrail`): `Guardrail{Name, Scope, Check}` and
   an ordered `Chain`. A trip returns a typed `*TripwireError`
   (`errors.Is(err, guardrail.ErrTripwire)`) and aborts the turn; it is
   never fed to the model as a retryable tool error.
   - Tool scope runs in `ToolService.ExecuteOne` — the single execution
     choke point for built-in, plugin, and **MCP** tools (external tools
     are already marked untrusted by registry membership; guardrails
     add no bypass). Output scope inspects the raw result in the same
     place before persistence/model. Input scope runs once per turn in
     `runTurnLoop` before any model call.
   - Guardrails are **additional** to governance/never-allow/
     destructive/PreToolUse gates and cannot loosen them.
   - **Decision: default ON as a pass-through chain.** With no
     guardrails registered every check is zero-cost. Registration is
     host API only (`Session.RegisterGuardrail`), never model-callable.
     `REFLECT_GUARDRAILS=off` disables the layer (escape hatch).
3. **Approval UX completion (G03 remainder)**: the TUI permission and
   high-risk approval cards already offered once/session/project
   (permission) and once/session/next-5 (approval). Added
   **`[R]` reject-all-pending** to both prompts: denies the active
   prompt and every queued prompt of that kind fail-closed, with a
   transcript note. The line-mode prompt (`cmd/prompt_input.go`) has no
   queue, so it is unchanged.

## Merge dependency (P0-1 permission collapse)

Built against the current 5-tier engine. No tier-collapse work is done
here. On merge with `feat/permission-collapse`:

- `PermissionEngine.PolicyVersion()` (in
  `internal/engine/safety/approval_data.go`) fingerprints
  `Autonomy.String()` + DryRun + governance + never-allow. If P0-1
  renames/replaces tiers, update that one function's inputs; old
  records then re-prompt (safe) rather than mis-honor.
- Record `decisionInputs.autonomy` is informational only; honoring
  never keys on the tier enum, so renames cannot make stored records
  unparseable.
- `clone()` in `permission_engine.go` must keep propagating
  `ApprovalHook` if the engine struct is reshaped.

## Scope shipped

- `internal/engine/safety/approval_data.go` — record, canonical args
  hash, policy fingerprint, seal/verify, revalidation verdicts.
- `internal/engine/safety/permission_engine.go` — `ApprovalHook` field
  (+ clone propagation); pre-prompt persist/honor and post-prompt
  decision recording in `promptDecisionWithSummary`. Nil hook = exact
  historical behavior.
- `internal/engine/pending_approval_store.go` — file store +
  securitylog chain binding/verification; `PermissionService`
  integration (`SetPendingApprovalStore`, `ResumePendingApproval`,
  `ConsumePendingApproval`, `RejectAllPendingApprovals`,
  `PendingApprovals`).
- `internal/engine/session.go` — every engine session installs the
  store (sessions-dir sidecar + default securitylog chain); evaluation
  sessions repoint both into the trial state dir.
- `internal/guardrail/guardrail.go` — scopes, chain, typed tripwire,
  env escape hatch.
- `internal/engine/tool_service.go` — tool/output guardrail checks in
  `ExecuteOne`; pending-approval consumption after execution attempt.
- `internal/engine/stream.go` — input guardrail per turn; abort turn
  on tool/output tripwire after results are appended.
- `internal/engine/guardrail_wiring.go` — `Session.RegisterGuardrail`.
- `cmd/chat_update_prompts.go`, `cmd/chat_view.go` — `[R]`
  reject-all-pending in permission + approval prompts and cards.
- `internal/securitylog/securitylog.go` — bugfix found by this work:
  `loadChain` reused one `Event` across lines, leaking omitted
  (`omitempty`) fields into the next entry's hash recomputation.

## Verification

- `go test ./internal/guardrail/...` — per-scope trips, pass-through,
  disabled/env-off, scope isolation.
- `go test ./internal/engine/safety/` — args-hash canonicalization,
  seal/verify, honor/reprompt(tampered args, policy, expiry, pending)/
  reject-integrity(tampered record) verdicts, policy-version stability
  and change sensitivity.
- `go test ./internal/engine/ -run 'PendingApproval|Guardrail'` —
  serialize→restart→resume happy path (fresh service+store, no second
  prompt), tampered-args and tampered-record-file re-prompt,
  policy-version mismatch re-prompt, expired re-prompt, reject-all,
  consume-after-execution, no-store legacy behavior; guardrail
  tool/output/input trips through the real tool service and stream.
- `go test ./cmd/ -run 'RejectAll|Permission|Approval'` — reject-all
  drains active + queued permission and approval prompts; cards
  advertise `[R]`.
- `go build ./...`, `gofmt` clean.
