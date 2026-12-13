# Top20 improve3 batch B: one unified 32 KiB startup instruction budget

Base: `main` @ fbfdad7d. Branch: `feat/improve3-batch-b`.
Source: `docs/plans/top20-improve2-batch-d.md` item 2, whose out-of-scope note
deferred exactly this change ("Folding cross-agent bytes into the 32 KiB
instruction total is a separate prompt-behaviour change").

## Evidence (current code at base)

- `internal/config/instructions.go`: the AGENTS/ZERO loader caps each file at
  8 KiB pre-expansion (`maxInstructionFileSize`) and the summed *content* of
  the user file + project chain at 32 KiB (`maxInstructionTotalSize`),
  shedding lowest precedence first (user DROPPED first, then root→leaf).
- `internal/config/config.go`: cross-agent files (CLAUDE.md etc.) are loaded
  separately, each capped at 10 KiB (`maxAgentsMDSize`), with **no** total
  cap — seven files could add up to 70 KiB on top of the AGENTS 32 KiB.
- `internal/config/hierarchy.go`: unscoped `.reflect/rules/*.md` at startup
  (`GlobalRules`) get their own 8 KiB/file cap and a *separate* 32 KiB
  formatting budget in `FormatLoadedInstructions`, truncating tail files
  mid-block. So startup prompt instruction bytes could reach
  32 KiB (AGENTS) + 32 KiB (rules, formatted) + ~70 KiB (cross-agent).
- `internal/config/inspector.go`: `LoadInstructionInventory` is already the
  single source the prompt (`BuildDeferredContextWithDirs`) and `/context`
  consume, and it lists every source — the natural place to apply one budget.

## Decision: one combined budget, unchanged size

- **One 32 KiB total** (`maxInstructionTotalSize`, unchanged) now covers all
  startup-loaded instruction *content* for the primary workspace:
  user ZERO.md + project AGENTS/ZERO chain (unscoped, i.e. startup-loaded)
  plus cross-agent files + unscoped `.reflect/rules`.
- **Bytes counted** are the same unit every source already used: included
  content length (`len(Content)`; cross-agent `Injected`), after each
  source's per-file cap and after `@`-expansion/frontmatter handling.
  Prompt labels/headers/warnings are not counted — exactly as the existing
  AGENTS total never counted its `## Project guidelines` labels.
- **Per-file caps are kept, not unified:** AGENTS/ZERO 8 KiB pre-expansion,
  cross-agent 10 KiB, hierarchy/rule files 8 KiB (`MaxHierarchyFileBytes`).
  They bound a single file; the unified total bounds their sum. (Unifying
  them to 8 KiB would silently shrink cross-agent files that are legal
  today; keeping them preserves every existing fixture's per-file result.)

## Precedence order (shed lowest first)

Retention precedence, lowest → highest. On overflow the excess is shed in
this exact order; within a tier, files shed in emission order. Constants:
`instructionTierUser`, `instructionTierCrossAgent`, `instructionTierRule`,
`instructionTierProject` in `instructions.go`.

| Tier | Source | Intra-tier order | Rationale |
| --- | --- | --- | --- |
| 0 | User `~/.reflect/ZERO.md` | (single file) | Existing AGENTS semantics: personal preference is lowest; project guidelines win on conflict. Unchanged. |
| 1 | Cross-agent files (CLAUDE.md etc.) | `crossAgentFileTable` order | Secondary/foreign formats written for other tools. In a reflect session the repo's own reflect-native files are authoritative, so a compatibility CLAUDE.md must never evict AGENTS.md or `.reflect/rules`. Table order is the established emission order. |
| 2 | Unscoped `.reflect/rules/*.md` | filename order | Reflect-native but *supplementary* project rules (the hierarchy layer is additive on top of the primary AGENTS loader). Native supplements outrank foreign formats, but the canonical AGENTS.md chain outranks supplements. Later filenames (e.g. `zz-override.md`) retain longer, matching the general→specific emission principle used within the AGENTS chain. |
| 3 | Project AGENTS/ZERO chain | git-root → cwd | The canonical, spec'd instruction files. Root (general) sheds before leaf (most specific); the leaf file is retained longest — the same intra-chain behaviour the existing AGENTS-only cap has today. |

Emission (prompt) order is **not** changed: user, AGENTS chain, rules,
cross-agent, extras — as today. Shed/retention precedence is deliberately
decoupled from emission order for tiers 1–2 (the same decoupling the
32 KiB budget already applied to the user file, which is emitted first and
shed first). Under budget nothing is shed, so the decoupling is invisible.

## Mechanics

- `LoadInstructionInventory` is the single application point. It now loads
  the AGENTS chain with the standalone total cap skipped
  (`instructionLoadOptions.skipTotalCap`, new), partitions startup/deferred,
  loads global rules + cross-agent records as before (per-file caps applied
  in their loaders), then calls
  `applyUnifiedInstructionBudget(startup, crossAgent, globalRuleFiles)`.
  Paths-scoped AGENTS files and scoped rules are **not** startup-loaded and
  do not consume the budget (fixing a legacy quirk where scoped files
  counted toward the standalone cap in the inventory path and could shed
  startup files despite never being injected at startup).
- Shedding mirrors `applyInstructionTotalCap` semantics per file: if the
  remaining excess covers the file it is dropped entirely
  (`Content=""`, `Dropped=true`, `Truncated=true`; cross-agent `Injected=0`),
  otherwise the single boundary file is truncated to fit
  (`Truncated=true`) and shedding stops. Final included total is exactly
  ≤ 32 KiB of content.
- `CrossAgentInstruction` gains `Dropped`; `Injected`/`Truncated` now
  describe the *final* post-unified state. `Text()` of a dropped record is
  `""` (nothing injected).
- After shedding, `GlobalRules.Text` is re-rendered from the surviving
  (non-dropped) rule files with no second formatting budget — the unified
  budget has already decided inclusion, so the old 32 KiB formatter budget
  must not re-truncate (or emit its mid-block marker) on top. Rendering
  itself is unchanged (`Hierarchy instructions (<path>):\n<content>` blocks
  joined as before; new `formatHierarchyFiles` helper in `hierarchy.go`
  shares block construction with `FormatLoadedInstructions`).
  `prepareHierarchyFile` now also sets `Truncated` when its 8 KiB cap cuts
  a file (previously warning-only), so flags are truthful everywhere.
- Prompt rendering on overflow: dropped/truncated AGENTS files already warn
  inside `FormatInstructions`. `BuildDeferredContextWithDirs` skips dropped
  cross-agent records and appends one combined warning listing dropped
  cross-agent + rule paths (shed order):
  `[WARNING: instruction files dropped due to the 32KiB total instruction cap: …]`.
  Partially truncated cross-agent/rule content is emitted truncated without
  an inline marker, matching the pre-existing prompt behaviour for per-file
  cross-agent truncation (the inspector carries the exact included bytes).
- `startupInstructionPaths` (HierarchyForPath's already-delivered set) now
  derives from `LoadInstructionInventory().Startup` (non-dropped entries) —
  the same final included set the prompt used — instead of re-running the
  standalone AGENTS-only cap, which could disagree with the unified result.

### Kept separate, deliberately

- **Standalone loader** (`LoadInstructionFilesFrom`/`LoadAgentsMDFrom`,
  used by diagnostics, workspace/add-dir context, welcome status): keeps
  its AGENTS-only 32 KiB cap. It is a legacy single-purpose API, not the
  startup prompt path; changing it would alter non-prompt callers.
- **Additional directories** in `BuildDeferredContextWithDirs`: keep the
  existing per-directory AGENTS-only cap and `skipUser` dedup. They are
  operator-supplied secondary workspaces appended after the primary;
  the unified budget governs the primary workspace's startup sources.
- **On-demand hierarchy** (`HierarchyForPath`, scoped rules/subtree files
  delivered per tool access): keeps its own `DefaultHierarchyBudgetBytes`
  per-access budget. It is not startup-loaded content.

## /context inspector

`FormatInstructionInventory` now reports the final state under the unified
budget from the inventory records (single source, no re-reads):

- Startup lines: `truncated (included N bytes)` / `dropped: 32KiB total cap
  (included 0 bytes)` — N is final included content.
- Cross-agent lines: `dropped: 32KiB total cap (injected 0 bytes)` for a
  unified-dropped file (no longer claimed "startup-loaded"); otherwise the
  existing `truncated (injected N bytes)` now reflects post-unified bytes.
- Hierarchy rule lines (unscoped): `dropped: 32KiB total cap (included 0
  bytes)` / `truncated (included N bytes)` from the matching
  `GlobalRules.Files` entry. Scoped rules are on-demand and unchanged.
- Lines for fully included files are byte-identical to before.

## Identity guarantee

When total included content ≤ 32 KiB, `applyUnifiedInstructionBudget` is a
no-op and the prompt is byte-identical to pre-change output for the same
fixture (emission order and every rendering string unchanged; the only
code path that re-renders is `GlobalRules.Text`, whose unbounded rendering
equals the old rendering whenever the old formatter budget did not bite —
all existing fixtures). Pinned by tests reusing the existing cross-agent /
inventory fixtures and by every pre-existing snapshot test, unchanged.

## Tests

New (in `internal/config`, plus one `/context`-adjacent cmd-level check via
existing patterns where applicable):

- Combined overflow across sources sheds lowest first
  (user → cross-agent in table order → rules in filename order → AGENTS),
  project AGENTS intact; deeper overflow then sheds root AGENTS before leaf.
- Partial boundary truncation: excess smaller than the boundary cross-agent
  file truncates only it (`Injected` final), everything above intact.
- Per-file caps still enforced under the unified total (AGENTS 8 KiB,
  cross-agent 10 KiB, rule 8 KiB) with no file dropped when the post-cap
  sum fits.
- Under-budget identity: all sources present, none flagged, prompt contains
  each source's verbatim block and no cap warnings.
- Inspector marks a dropped cross-agent file (and dropped rule) with final
  included bytes.
- User-file dedup preserved (existing tests + extras path unchanged).

Run: `go build ./...`,
`go test ./internal/config/... ./cmd/ -run 'Context|Instruction'`, `gofmt`.

## Out of scope

- Unifying per-file caps (kept: 8 KiB AGENTS/rules, 10 KiB cross-agent).
- Folding additional-directory or on-demand hierarchy bytes into the total.
- Changing emission order or any under-budget prompt byte.
