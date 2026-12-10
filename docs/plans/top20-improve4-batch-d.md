# Top20 improve4 batch D: session-total hierarchy budget (bytes-aware claim)

Base: `main` @ c99bc5a4. Branch: `feat/improve4-batch-d`.
Source: `/tmp/opencode/top20-audit5.md` candidate 8 (audit4 design item,
still open at base).

## Evidence (current code at base)

- `internal/tool/tool.go:291` (base): `HierarchyClaim func(string) bool` —
  a bool per file, no byte accounting anywhere in the seam.
- `internal/engine/tool_service.go:81` (base):
  `claimHierarchyInstruction` records the path in a bool map at collect
  time and never un-records it.
- `internal/tool/hierarchy.go:127` (base): the claim is consumed while
  collecting candidates, *before* formatting — so a file the per-call
  formatter (`config.FormatLoadedInstructions`, 32 KiB at
  `internal/config/hierarchy.go:83`) then truncates away entirely has
  its claim burned, is counted nowhere, and is never redelivered.
- The only bound was per call: distinct files claimed across a long
  session were unbounded in total.

## Decision: session budget, reserve/settle claim, exact delivered bytes

### Budget value (tuneable default, needs product sign-off)

- **Default: 256 KiB per session** (`config.DefaultHierarchySessionBudgetBytes`
  = `256 << 10`), i.e. 8× the unchanged 32 KiB per-call budget.
  Rationale: a session that touches many subtrees legitimately delivers
  one subtree AGENTS.md (≤8 KiB/file cap) or scoped rule per area; 256 KiB
  covers ~32 max-size files / 8 full per-call appends before the session
  goes quiet, which is generous for real sessions while bounding
  hierarchy text to a small fraction of a long transcript
  (256 KiB ≈ 64K tokens at the repo's 4 bytes/token proxy, spread over
  the whole session rather than one result). The audit suggested
  starting at 128 KiB (4×); 256 KiB was chosen as the less disruptive
  bound — either value only ever *reduces* injected bytes versus base.
  **This number is flagged as a tuneable default needing product
  sign-off**; it is implemented now as a documented constant so tuning
  is a one-line change.
- **Override:** `REFLECT_HIERARCHY_SESSION_BUDGET_BYTES`, resolved by
  `config.HierarchySessionBudgetBytesFromEnv` following the repo numeric
  env convention (TrimSpace + Atoi + >0, as in
  `REFLECT_DAEMON_MAX_CONCURRENT`): unset/empty/zero/negative/unparseable
  (including overflow) falls back to the default. `ToolService` resolves
  it once, lazily at first claim under `hierarchyMu`, so zero-value
  services behave like constructor-built ones.
- **Exhausted budget = append nothing.** Tools are unaffected
  (fail-open to no hierarchy text, per the existing hierarchy.go policy);
  the triggering tool result is returned verbatim.

### Accounting unit

- The unit is **delivered block bytes**: for each file,
  `config.HierarchyBlockBytes(f)` = the formatted block
  (`Hierarchy instructions (<path>):\n<content>`), which is exactly what
  `FormatLoadedInstructionsWithReport` reports per file as
  `DeliveredBytes` (post-truncation, pre-trailing-newline-trim).
  This differs from the audit's `len(f.Content)` sketch: block bytes are
  the formatter's own budget unit, so "fully delivered" is the exact
  predicate `DeliveredBytes == BlockBytes`.
- Not counted: inter-block separator bytes, the truncation marker, and
  the tool layer's `\n\n` joiner (the improve3-batch-b precedent also
  excludes labels/headers from its unified total; here the header *is*
  counted because it is part of the formatter budget unit, separators
  and marker are bounded per-call overhead — ≤1 byte/file plus one
  ~55-byte marker — documented, not billed). The session total is
  therefore `Σ DeliveredBytes` over all settlements, exactly.
- The per-call 32 KiB cap is unchanged. When a claimer is wired, the
  formatter budget for a call is
  `min(32 KiB, Σ allowed + (kept-1))`: the `kept-1` term is the separator
  bytes the formatter itself counts between blocks, so a fully reserved
  set formats in full and a session-capped last file delivers exactly
  its allowed bytes — no off-by-one against the session budget.

### The claim rule (exact)

Two-phase, per candidate file, in `appendHierarchyInstructionsForPaths`:

1. **Collect** candidates first (deduped within the call, first-seen
   order), with no claiming.
2. **Claim** each candidate against the session budget
   (`ClaimHierarchyInstruction(path, blockBytes)`) → `allowed` bytes.
   Refused (0/false) when the file is already delivered this session,
   another in-flight call holds a reservation for it, or the remaining
   budget (`budget − delivered − reserved`) is ≤ 0. `allowed` is
   `min(blockBytes, remaining)`; the reservation is recorded atomically
   under `hierarchyMu`, so concurrent read-only batches cannot
   double-spend the budget or double-claim a path.
3. **Format** the claimed files once under the budget above, obtaining
   per-file `DeliveredBytes` from
   `config.FormatLoadedInstructionsWithReport` (text byte-identical to
   the legacy `FormatLoadedInstructions`).
4. **Settle** every reservation exactly once with its delivered bytes
   (`SettleHierarchyInstruction(path, delivered)`), unconditionally —
   there is no return path between claim and settle. Settlement charges
   exactly the delivered bytes (never the reservation; over-delivery is
   clamped defensively) and applies the dedup rule:

   | Delivered | Session charge | Marked delivered (deduped forever)? |
   | --- | --- | --- |
   | `0` (truncated away by the per-call or session cap) | 0 | **No** — claim survives; a later call may deliver it |
   | `0 < delivered < candidate` and `< 8 KiB` threshold | delivered | **No** — stub fragment; bytes counted, claim survives |
   | `delivered >= 8 KiB` partial (`config.HierarchyPartialClaimThresholdBytes`, tied to the 8 KiB/file cap) | delivered | **Yes** |
   | `delivered == candidate` (full block) | candidate | **Yes** |

**Why the threshold, and why there is no infinite re-append loop.** The
formatter has no resume offset: re-sending a partially delivered file
repeats the same prefix and never reaches its tail, so partials at/above
one max-size file's worth (8 KiB) are treated as delivered — re-sending
them would waste the per-call slot repeating bytes the model already
has. Below 8 KiB the delivery is a stub (often just a header fragment
when the budget ran out behind earlier files); withholding the claim
lets a later call — once those earlier files are marked delivered and
stop consuming the per-call budget — deliver it in full, at a bounded
waste of <8 KiB per retry, all of it charged to the session budget.
Termination: in any delivering call, the *first* kept file receives the
whole remaining per-call budget, so it is either fully delivered or
delivers ≥ min(threshold, per-call budget) — in both cases it is marked
delivered. Every call that delivers anything therefore permanently
retires at least one file, and zero-delivery calls charge nothing; the
sequence of calls cannot cycle. An oversized first file (>32 KiB block
via imports) delivers ~32 KiB ≥ threshold and is retired on first
contact, freeing later files on the next call.

**Content-hash dedup considered and rejected.** Keying dedup by
`(path, content-hash)` would re-deliver a file whose content changed
mid-session — *more* injection than base, contradicting the
"only shrinks" risk profile, and it would let a repeatedly edited
instruction file burn the session budget repeatedly. True partial
*resume* would need (path, hash, offset) state in the formatter, which
is a separate feature. Path-only dedup is unchanged from base; a file
edited after delivery is not re-delivered this session (unchanged
behaviour).

### Seam changes (minimal)

- `tool.ToolContext.HierarchyClaim` is now a `tool.HierarchyClaimer`
  interface (`ClaimHierarchyInstruction(...) (allowed, ok)` /
  `SettleHierarchyInstruction(path, delivered)`) instead of
  `func(string) bool`. One field, same name, same single call site
  family (`internal/tool/hierarchy.go`).
- `engine.ToolService` implements it (`ClaimHierarchyInstruction` /
  `SettleHierarchyInstruction` methods, wired as `HierarchyClaim: s`),
  replacing `claimHierarchyInstruction` and the bool map with seen set +
  reservation map + delivered/reserved counters, all under the existing
  `hierarchyMu`.
- Nil claimer (direct tool calls, unit tests) is unchanged in behaviour:
  always emit under the per-call cap only, no dedup, no session budget.
- `config.FormatLoadedInstructions` is unchanged (delegates to the new
  `FormatLoadedInstructionsWithReport`, which returns the identical
  text plus `[]DeliveredInstruction`); `config.HierarchyBlockBytes`
  exports the block-length unit. Callers that already had the correct
  included sets (`finishHierarchy`, startup paths) are untouched.

### Failure policy

Hierarchy delivery still never fails the triggering tool: no claimer,
no candidates, exhausted budget, or 0-byte delivery all degrade to
"append nothing" (exactly the tool result as before). A reservation
leaked by a hypothetical future caller that claims without settling
would block that one path and shrink the remaining budget for the
session — fail-quiet, never fail-closed on the tool itself; the sole
production caller settles unconditionally.

## Tests

- `internal/config`: report exactness (full / partial-50 / truncated-away
  entries, exact-fit boundary, zero-budget default, text byte-identical
  to legacy formatter); env resolution table (unset/blank/garbage/
  zero/negative/overflow → 256 KiB default, valid and whitespace-padded
  values honoured); constant relations (256 KiB = 8× per-call, threshold
  = 8 KiB file cap).
- `internal/engine` (`tool_service_hierarchy_test.go`): delivered-bytes
  accounting exact across full/partial/re-claim (reservations released,
  not burned); truncated-away (0) does not burn the claim and redelivers
  in full; threshold rule (at = burned, below = counted but claimable,
  small-but-full = burned); exhaustion stops all further delivery;
  settle defenses (orphan settle no-op, over-delivery clamped);
  20-way concurrent claims grant exactly the budget; env override and
  invalid-env fallback through a real `ToolService`; zero-value service.
- `internal/tool`: existing hierarchy suite adapted to the claimer seam
  (fake mirrors the engine dedup rule), plus a new end-to-end test:
  six ~7.5 KiB rules overflow the per-call budget on first Read — the
  stub-delivered and truncated-away rules' claims survive and deliver
  on the next Read, fully delivered rules never reappear, and the
  per-call cap still bounds the first append.
- Run: `go build ./...`,
  `go test ./internal/tool/ ./internal/engine/ ./internal/config/`,
  `gofmt`.

## Out of scope

- Tuning the 256 KiB default beyond the env override (product sign-off
  item, flagged above; changing the constant is the follow-up).
- (Path, content-hash) dedup and formatter resume offsets for partials.
- Folding startup / additional-directory instruction bytes into this
  session budget (kept separate, as in improve3-batch-b: this budget
  governs on-demand tool-result hierarchy delivery only).
- A `Remaining()` peek on the claimer to skip candidate collection once
  exhausted (collection cost is per accessed path and pre-existing;
  claims simply refuse).
