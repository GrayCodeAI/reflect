# Top20 improve3 batch D: TUI surface for persisted pending approvals

Base: `main` @ fbfdad7d. Branch: `feat/improve3-batch-d`.
Source: `/tmp/opencode/top20-audit4.md` close-second #9 ("below the cut").

## Evidence

- Approval-as-data (P1-2, `docs/plans/top20-p1-approval-data.md`) persists a
  `safety.PendingApproval` record per session
  (`<sessionID>.pending-approvals.json`, 5-minute TTL, args-hash +
  policy-version bound, securitylog chain-pinned) before the user is
  prompted, so a crash/interrupt between prompt and execution does not lose
  the decision.
- `PermissionService.PendingApprovals()` and
  `RejectAllPendingApprovals()` (`internal/engine/pending_approval_store.go`)
  had **zero production callers in `cmd/`**: records surviving a
  crash/interrupt were invisible and unrejectable until expiry. The
  `RejectAllPendingApprovals` docstring claimed "(the TUI
  reject-all-pending action)", but the TUI `[R]` key only drains the
  in-memory prompt queues (`cmd/chat_update_prompts.go`) — it never touches
  the persisted store.
- There was also no single-record reject and no way for a host to record a
  late approval decision for a still-`pending` persisted record from a UI;
  the only decision paths were the live prompt hook and
  `ResumePendingApproval` (which honors only already-`approved` records at
  replay time, revalidating exact args + policy).

## Surface design

New TUI slash command **`/approvals`** (`cmd/chat_subcommand_approvals.go`,
registered in `subcommandRegistry` via `init()`, and advertised in
`internal/features/commands/catalog.go` `BuiltInDescriptions` +
`BuiltInCategories` — the catalog/registry pair is validated together by
`validateChatCommandComposition` and `TestBuiltInCommandsHaveHandlers`):

- `/approvals` (also `show`/`status`/`list`) — read-only list from the live
  session's `PermSvc().PendingApprovals()`: tool-call id, tool, status,
  short args hash (first 12 hex chars), created, expires (with an `expired`
  marker). Listing never mutates the store (it is a plain `FilePendingApprovalStore.List`).
  Empty state: "No persisted pending approvals for this session."
- `/approvals approve <tool-call-id>` — records the user's decision on a
  persisted `pending` record via the new engine API
  `PermissionService.ApprovePendingApproval(id, nil)` (see below).
- `/approvals reject <tool-call-id>` — deletes one record via the new
  `PermissionService.RejectPendingApproval(id)`; a replayed call then
  re-prompts instead of being honored.
- `/approvals reject-all` — drains the persisted store via the existing
  `RejectAllPendingApprovals()` (distinct from the prompt-card `[R]`,
  which only denies queued in-memory prompts).

`/permission approvals [...]` delegates to the same handler, so the surface
is discoverable from the permission center as well.

This is deliberately **TUI-only**: the command needs the live session's
`PermissionService`, which carries the pending-approval store, the session
id provider, and the current policy version used for revalidation. Line
mode has no live interactive session to attach to, and print/exec mode
never dispatches slash commands. A standalone `reflect approvals` CLI was
assessed and skipped: approvals are session-scoped, and a bare CLI process
has no live `PermissionEngine` to revalidate policy against — reconstructing
one from settings could drift from the policy the records were minted
under. Noted here rather than shipped half-honest.

## Engine API (approval semantics unchanged at honor time)

`internal/engine/pending_approval_store.go`:

- `ApprovePendingApproval(toolCallID string, args map[string]interface{}) (record, reason, error)`:
  1. Loads the record; integrity first (schema, record hash, securitylog
     chain). Any integrity failure deletes the record and refuses —
     mirroring `ApprovalRejectIntegrity` semantics in
     `internal/engine/safety/approval_data.go` ("delete the record; do not
     honor").
  2. Expiry and current policy-version (`perm.PolicyVersion()`) are
     rechecked; stale records are deleted and refused with the same reason
     strings `RevalidatePendingApproval` uses ("pending approval expired",
     "policy version changed since approval"), i.e. a replay re-prompts.
  3. A `pending` record is re-saved as `approved` (sealed + chain-bound by
     the store, expiry unchanged — `WithStatus` never extends lifetime).
     An already-`approved` still-valid record is returned unchanged.
     Any other status is refused and deleted.
  4. When `args` is non-nil, the result is additionally verified through
     the existing `ResumePendingApproval` path: tampered args make it
     refuse ("tool args changed since approval") and delete the record,
     exactly like the pre-prompt hook's stale-record handling. When `args`
     is nil (the TUI case — raw args are never stored, only their hash),
     decision recording stops at step 3 and **honoring still happens only
     at replay**, through `ResumePendingApproval` / the pre-prompt hook,
     which revalidate the exact args hash + policy. Approving in the TUI
     therefore never executes anything and never bypasses revalidation.
- `RejectPendingApproval(toolCallID string) (bool, error)`: single-record
  counterpart of `RejectAllPendingApprovals` (both go through
  `FilePendingApprovalStore.Delete`/`RejectAll`, matching the prompt
  hook's rejected-record handling).
- Docstrings corrected at the API site: `PendingApprovals` and
  `RejectAllPendingApprovals` now name the real caller (`/approvals` in
  the TUI) and state that listing is read-only and that prompt-card `[R]`
  is a separate in-memory drain. Behavior of the existing APIs is
  unchanged (pinned by the pre-existing pending-approval test suite).

## Out of scope

- `reflect approvals` CLI (see design note above) and any line-mode/print
  surface.
- Executing/replaying the original tool call from `/approvals`: records
  bind only the args hash, not the args, so a late approval can only make
  a future replay honor without re-prompting — it cannot fabricate the call.
- Daemon/ACP pending-approval surfaces (no live TUI prompt there today).

## Verification

- `go build ./...`
- `go test ./internal/engine/ ./cmd/ -run 'Approval|Pending'`
- Full `go test ./cmd/` if feasible; `gofmt` clean on touched files.
- Engine tests (`pending_approval_store_test.go` additions): approve a
  seeded pending record then `ResumePendingApproval` honors exact args and
  rejects tampered args; approve with tampered args refuses and deletes;
  expired and tamper-evidence-corrupted records refuse approval and are
  removed; single reject removes only the named record.
- Command tests (`cmd/chat_subcommand_approvals_test.go`): registry +
  catalog wiring; list renders seeded pending/approved entries (tool,
  status, short hash, created/expires) and does not mutate the store file;
  empty state; approve/reject/reject-all flows through the handler
  (including expired-record refusal); usage errors.
