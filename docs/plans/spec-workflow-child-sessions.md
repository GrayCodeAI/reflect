# Spec & Implementation Plan: Iterative `/spec` Workflow & Child Sessions

## Goal

Encode an iterative project-building workflow directly in Reflect and package a companion workflow skill in `graycode-skills`:

1. **Detailed spec + interactive model interview** inside `/spec`, with full selectable-option UX in both TUI and `reflect web`.
2. **Interactive HTML mockups** served from an isolated ephemeral loopback origin (`127.0.0.1:0`) with live reload and browser launch, feeding approved mockups into design and build context.
3. **Piece-by-piece breakdown and build** with phase checkpoints inside `/spec` instead of one-shotting everything after a single approval.
4. **Throw-out & restart with learnings** (`/spec restart` and `SpecRestart`) that archives the abandoned attempt, writes structured `learnings.md`, optionally stashes/resets workspace state only with explicit confirmation, and starts a clean attempt pre-seeded with what was learned.
5. **Main-thread decomposition + durable, resumable child sessions** (`Agent` / `MultiAgent`, `/children`, `/resume`) with preserved git worktree branches and explicit approval when spinning off write-capable implementation children from Plan mode.

## Slices

1. **Slice 1 — `/spec` foundations, `SpecInterview`, and rich TUI `AskUserQuestion`**
   - Register `ProposalTool` and `DesignTool` in `cmd/harness_tool_plugins.go`.
   - Promote active spec tools onto the model-visible tool surface while a spec workflow is active.
   - Fix `constitutionForPrompt` cache bug and `AskUserQuestion` naming in `specStageSystemPrompt`.
   - Add `SpecInterviewTool` writing `.reflect/specs/<slug>/interview.md` and inject `interview.md` / `learnings.md` during active spec turns.
   - Wire `SetAskUserQuestionFn` in the TUI with keyboard-navigable single-select, multi-select, custom "Other" input, and Esc cancel.
2. **Slice 2 — Interactive HTML mockups & isolated loopback preview server**
   - Add `internal/mockup` loopback server (`127.0.0.1:0`), path-safe root serving, prototype-safe CSP, SSE live reload (`/__reflect_reload`), and auto-index.
   - Add `SpecMockupTool` (`write`, `preview`, `list`, `approve`, `stop`), `/spec mockup` subcommands, and separate-origin preview links in `reflect web` session activity.
3. **Slice 3 — Piece-by-piece phase checkpoints & `/spec restart`**
   - Bridge `tasks.md` tasks into `TaskStore` on `ApproveImplementation`, add `SpecAdvancePhaseTool`, `/spec phases`, `/spec next`, and compact active-spec build context during `SpecStageImplementing`.
   - Implement `internal/spec/archive.go` attempt archiving & restart (`ArchiveAndRestart`), `SpecRestartTool` (confirmation-gated), and `/spec restart`.
4. **Slice 4 — Durable resumable child sessions & Plan-mode approval gate**
   - Preserve git worktrees & branches by default for write-capable `isolation=worktree` child sessions, returning `child_session_id`, `worktree_path`, and `worktree_branch`.
   - Persist child sessions via `session.Save` with `ParentSessionID`, `DelegationDepth`, `Name`, and worktree `CWD`; honor `resume_from` with saved transcript and worktree `CWD`.
   - Auto-attach active `/spec` and `/plan` context files into child prompts.
   - Enable `Agent` and `MultiAgent` in `PlanModelTools` and allow spawning write-capable child sessions from Plan mode behind an explicit approval prompt (defaulting to worktree isolation).
   - Add `/children` TUI slash command and surface child-session lineage in `reflect web`.
5. **Slice 5 — Companion skill in `graycode-skills`**
   - Add `categories/workflow/spec-driven-build/SKILL.md`, update `README.md`, and verify with `python3 tools/update_registry.py --check`.
