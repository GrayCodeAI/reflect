# P1-3: Instruction hierarchy completion (G18 step 2)

Status: Implemented on the `main` baseline (8525e51a), pending rebase onto P0-2 before merge. Tests pass on this baseline; see Verification.
Source: report `reports/Top harness features for Reflect.md` P1-3 (~lines 307-315), matrix row G18; audit `research_notes/Top harness features for Reflect/reflect_audit.md` §5. Concepts only from Claude `paths:` rules + subtree load (<https://code.claude.com/docs/en/memory>) and Cline per-rule toggles (<https://docs.cline.bot/features/cline-rules>); no code copied.
Existing: single-file first-match AGENTS.md loader, 10 KB cap, ancestor walk to filesystem root (`internal/config/config.go:35-68` on main); `@path` reference expansion bounded by git root/depth 3 (`internal/config/context_refs.go`); cross-agent files (CLAUDE.md/GEMINI.md/.cursorrules/copilot/crush) loaded unconditionally (`config.go:194-210` on main). P0-2 (ancestor merge, ZERO.md) is a prerequisite per the report sequencing table and is being built in parallel on `fix/instruction-loader-truth`.
Decision: Adopt-host (G18 step 2), additive-only against the P0-2 loader rewrite.

## Conventions chosen

- **Scoped rules**: `.reflect/rules/*.md` under the git root, plus any `AGENTS.md` (root or subdirectory) carrying a `paths:` frontmatter key. Only `paths:` scopes; other frontmatter keys (`globs:`, `alwaysApply:`, `description:`) are ignored for scoping so existing AGENTS.md files keep loading verbatim (this repo's own AGENTS.md uses `globs:`+`alwaysApply:` and must not be scoped out).
  - Accepted forms: block list (`paths:` + `- item`), inline list (`paths: ["a", "b"]`), single value (`paths: "src/**"`).
  - Glob semantics: patterns match the accessed path relative to the git root, segment-wise; `**` matches zero or more segments; a pattern without `/` matches the basename at any depth; a trailing `/` means everything below. Example: `paths: ["src/**/*.go", "*.md"]`.
  - Rule files always have frontmatter stripped. AGENTS.md frontmatter is stripped only when `paths:` is present; otherwise content is passed through untouched (backward compatible).
- **Unscoped rules** (`.reflect/rules/*.md` without `paths:`) load at session startup via `GlobalRules`, appended in `BuildDeferredContextWithDirs`.
- **Scoped primary**: a `paths:`-scoped root AGENTS.md is excluded from the startup prompt (`PrimaryAgentsMDPathScoped` gate) and delivered on demand on matching access.
- **Subtree AGENTS.md**: on accessing a path, AGENTS.md files from the git root down to the accessed file's directory are candidates (first existing per directory, mirroring primary-loader priority `AGENTS.md` then `.agents/AGENTS.md`). The startup primary is excluded when unscoped; scoped files in the chain must glob-match.
- **On-demand seam**: `FileReadTool.Execute` (text/minify/ranged returns only; never binary/image) appends applicable hierarchy instructions to the tool result via `internal/tool/hierarchy.go`. Per-session dedup: `ToolContext.HierarchyClaim` (supplied by `engine.ToolService.claimHierarchyInstruction`, tool_service.go) returns true once per instruction file per session. Grep/Glob/Write/Edit accesses do not trigger loading (documented limitation; Read is the lightest clean seam — system-prompt injection mid-session would require engine changes).
- **`@import` / `@ref`**: both spellings expand in hierarchy-loaded files (`expandHierarchyImports`). Depth cap 3 (`MaxImportDepth`), recursion-stack cycle detection, per-import 128 KiB cap, missing/denied/cyclic imports become inline `# [hierarchy] import skipped (...)` markers plus returned warnings — never a load failure. In-root and user-config-dir (`~/.reflect`, settings dir) imports are allowed; anything else is external and requires `HierarchyOptions.ApproveExternalImport` (nil = deny). The Read hook wires the session `AskUserFn` as approver ("yes" prefix approves); startup loads pass nil (deny + warn). The primary loader (`context_refs.go`) accepts the `@import` spelling via `parseReferenceLine` but stays fail-closed: external targets are refused by the existing git-root boundary, since it has no approver to consult.
- **Per-format toggles**: `settings.json` field `instruction_formats` (map, keys `claude|gemini|cursor|copilot|crush`, absent = enabled). User-scope only: stripped by `projectSafeSettings`, so a repo cannot re-enable a format the user disabled. CLI keys: `instruction_formats` (read), `instruction_formats.<name>` (read/write via `SettingValue`/`SetGlobalSetting`). Gating site: `loadCrossAgentInstructionsWithSettings`.
- **Token budget**: additive constants in `hierarchy.go` — `MaxHierarchyFileBytes` 8 KiB/file, `DefaultHierarchyBudgetBytes` 32 KiB per load (bytes as conservative token proxy), mirroring the P0-2 spec caps (8 KiB/file, 32 KiB total in repo AGENTS.md). Budget truncation emits a marker + warning and never drops the file inventory.

## MERGE NOTES vs P0-2 (`fix/instruction-loader-truth`)

P0-2 rewrites the loader in `internal/config/config.go` (multi-level ancestor merge, ZERO.md, 8 KiB/32 KiB caps). This branch is additive on the main baseline; integrator rebases. Exact touch points on this branch:

| File | Function/area touched | Expected conflict vs P0-2 |
|---|---|---|
| `internal/config/config.go` | `BuildDeferredContextWithDirs`: scoped-primary skip (`PrimaryAgentsMDPathScoped`) + `GlobalRules` append | **High.** P0-2 rewrites this function for ancestor merge. Take P0-2's version, then re-add both hooks (skip scoped primaries at startup; append unscoped `.reflect/rules`). |
| `internal/config/config.go` | `loadCrossAgentInstructions` → delegate; new `loadCrossAgentInstructionsWithSettings` with per-format table | **High.** P0-2 likely replaces cross-agent loading. Re-apply the `FormatEnabled` gate per format in their registry. |
| `internal/config/hierarchy.go` (new) | `primaryAgentsMDPath` duplicates P0-2's primary selection; budget constants duplicate P0-2 caps | **Medium (semantic).** Replace `primaryAgentsMDPath` with P0-2's resolver; keep only one cap source (values already match the spec). If P0-2 loads subtree files at startup, `HierarchyForPath` must exclude startup-loaded files (extend the current primary-exclusion) or pre-claim them via `HierarchyClaim`. |
| `internal/config/settings.go` | `Settings.InstructionFormats` field; `projectSafeSettings` strip; `MergeSettings` merge; `SettingValue`/`SetGlobalSetting` `instruction_formats.*`; helpers `instructionFormatFromSettingKey`, `parseBoolSettingValue`, `mergeInstructionFormat` | **Low.** P0-2's scope is the loader; settings conflicts only if it also adds fields nearby. |
| `internal/config/context_refs.go` | `parseReferenceLine` accepts `@import <path>` | **Low.** Three-line acceptance change; keep if P0-2 rewrites expansion, and route primary `@import` through the approver then. |
| `internal/tool/tool.go` | `ToolContext.HierarchyClaim` field | None expected (P0-2 is config-only). |
| `internal/tool/file_read.go` | Three text returns wrapped in `appendHierarchyInstructions` | None expected. |
| `internal/tool/hierarchy.go` (new) | Read-hook append + `AskUserFn` external-import approver | None expected. |
| `internal/engine/tool_service.go` | `ToolService.hierarchySeen`/`claimHierarchyInstruction`; `HierarchyClaim: s.claimHierarchyInstruction` in the per-call `ToolContext` literal | None expected. |

Integrator checklist on rebase: (1) single cap source; (2) hierarchy `LoadAgentsMDFrom` replacement means scoped-primary detection should use P0-2's file list; (3) startup-loaded subtree files must not re-deliver on Read; (4) format toggles survive in the new loader's format registry; (5) `reflect verify` + loader tests green on the merged tree.

## Verification (main baseline)

- `go build ./...` — clean.
- `gofmt -l` on changed files — clean after `gofmt -w internal/config/settings.go`.
- Targeted tests: `go test ./internal/config/ -run 'TestHierarchy|TestParsePaths|TestMatchScoped|TestExpandContextReferencesImportLine|TestInstructionFormat'` (11 hierarchy tests incl. paths hit/miss, subtree, scoped primary + startup exclusion, import depth cap, import cycle, external deny/allow, missing-import warning, format toggle, budget truncation, frontmatter forms, glob table, `@import` in primary expander, toggle round-trip) and `go test ./internal/tool/ -run TestFileReadToolHierarchy` (2 tests: scoped rule + once-per-session dedup + non-matching path; subtree append).
- Full touched packages: `go test ./internal/config/... ./internal/tool/...` (see commit message / PR for final counts; `-race` run recorded there if performed).

## Out of scope / follow-ups

- `/context` inspector (P0-2 delivers file inventory; hierarchy files should be listed there on rebase).
- Triggering hierarchy loads from Grep/Glob/Write/Edit accesses.
- Session-total hierarchy budget (budget is per load; dedup bounds repeat delivery per file).
- Approving external imports through the permission engine (P1-2 seam) instead of `AskUserFn`.
